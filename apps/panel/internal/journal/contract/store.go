// Package contract exposes the audit writer used by authentication and the HTTP application.
package contract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

type Party struct {
	Kind  string     `json:"kind"`
	ID    *uuid.UUID `json:"id"`
	Label string     `json:"label"`
}

// Entry carries a display label collected before the action. Producers supply
// the masked label for a subscriber and the account name for an administrator.
type Entry struct {
	Action           string
	Actor, Target    Party
	Outcome, Refusal string
	Detail           json.RawMessage
}

type Login struct {
	AdminID           *uuid.UUID
	AdminLabel        string
	PeerIP            netip.Addr
	TwoFactor, Locked bool
	Refusal           string
}

type Writer struct {
	rules    map[string]predicate
	db       *sqlcgen.Queries
	counters redis.Cmdable
	clock    kernel.Clock
	logger   *slog.Logger
}

// db can be the operator transaction or the audit store used after a refusal.
func NewWriter(db sqlcgen.DBTX, counters redis.Cmdable, clock kernel.Clock, logger *slog.Logger) *Writer {
	if logger == nil {
		logger = slog.Default()
	}
	return &Writer{rules: auditDetailRules(), db: sqlcgen.New(db), counters: counters, clock: clock, logger: logger}
}

var refusalCode = regexp.MustCompile(`^[A-Z0-9_]{1,64}$`)
var ErrAuditStorage = errors.New("audit row could not be recorded")

func cutLabel(s string, maxUnits int) string {
	units := utf16.Encode([]rune(s))
	if len(units) <= maxUnits {
		return s
	}
	return string(utf16.Decode(units[:maxUnits]))
}

func (w *Writer) Record(ctx context.Context, e Entry) error {
	return w.append(ctx, e, nil, w.clock.Now())
}

func (w *Writer) append(ctx context.Context, e Entry, network *string, at time.Time) error {
	rule, known := w.rules[e.Action]
	if !known || !slices.Contains([]string{"admin", "api_token", "system", "anonymous"}, e.Actor.Kind) ||
		!slices.Contains([]string{"user", "node", "cascade", "node_policy", "admin", "api_token", "settings"}, e.Target.Kind) ||
		!slices.Contains([]string{"ok", "refused", "failed"}, e.Outcome) {
		return errors.New("invalid audit event")
	}
	var reason *string
	if e.Outcome == "refused" && refusalCode.MatchString(e.Refusal) {
		reason = &e.Refusal
	}
	detail := e.Detail
	if len(detail) > 0 && string(detail) != "null" && (rule == nil || !rule(detail)) {
		detail = nil
		w.logger.WarnContext(ctx, "audit detail dropped", "event", "audit.detail.dropped", "action", e.Action)
	}
	if string(detail) == "null" {
		detail = nil
	}
	err := w.db.AppendAuditEvent(ctx, sqlcgen.AppendAuditEventParams{
		At: at.UTC().Truncate(time.Millisecond), ActorKind: e.Actor.Kind, ActorID: e.Actor.ID, ActorLabel: cutLabel(e.Actor.Label, 64),
		Action: e.Action, TargetKind: e.Target.Kind, TargetID: e.Target.ID, TargetLabel: cutLabel(e.Target.Label, 128), Outcome: e.Outcome, Refusal: reason, Detail: detail, SourceNetwork: network,
	})
	if err != nil {
		return ErrAuditStorage
	}
	return nil
}

func loginNetwork(ip netip.Addr) string {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return "[redacted]"
	}
	if ip.Is4() {
		return netip.PrefixFrom(ip, 24).Masked().String()
	}
	// The TS labels always spell out the first three groups, even on ::1.
	a := ip.As16()
	return fmt.Sprintf("%x:%x:%x::/48", uint16(a[0])<<8|uint16(a[1]), uint16(a[2])<<8|uint16(a[3]), uint16(a[4])<<8|uint16(a[5]))
}

// RecordLogin runs after the outcome. A request for a second factor and a
// request made during lockout are not audit events.
func (w *Writer) RecordLogin(ctx context.Context, login Login) error {
	at := w.clock.Now().UTC()
	network := loginNetwork(login.PeerIP)
	target := Party{Kind: "admin", ID: login.AdminID, Label: login.AdminLabel}
	if target.ID == nil {
		target.Label = "unknown account"
	}
	e := Entry{Action: "auth.login", Actor: target, Target: target, Outcome: "ok", Refusal: login.Refusal}
	switch login.Refusal {
	case "":
		if login.AdminID == nil {
			return errors.New("missing authenticated audit actor")
		}
	case "INVALID_CREDENTIALS", "INVALID_TOTP":
		e.Outcome = "refused"
		e.Actor = Party{Kind: "anonymous", Label: "anonymous"}
		if !login.Locked {
			suppressed, err := w.countRefusal(ctx, network, at)
			if err != nil || suppressed {
				return err
			}
		}
	default:
		return nil
	}
	e.Detail, _ = json.Marshal(struct {
		TwoFactor bool `json:"twoFactor"`
		Locked    bool `json:"locked,omitempty"`
	}{login.TwoFactor, login.Locked})
	return w.append(ctx, e, &network, at)
}

// Increment and expiry form one Redis operation. Both counters keep Fastify's
// key and TTL so an existing window can span the transition.
const incrementWindow = `local n = redis.call('INCR',KEYS[1])
if n == 1 then redis.call('EXPIRE',KEYS[1],3660) end
return n`

func (w *Writer) countRefusal(ctx context.Context, network string, now time.Time) (bool, error) {
	window := now.Truncate(time.Hour)
	prefix := "audit:login-refused:" + strconv.FormatInt(window.UnixMilli(), 10) + ":"
	var source *string
	key := "net:" + network
	limit := int64(20)
	for {
		if w.counters == nil {
			w.logger.WarnContext(ctx, "audit counter unavailable", "event", "audit.login-cap.unavailable")
			return false, nil
		}
		n, err := w.counters.Eval(ctx, incrementWindow, []string{prefix + key}).Int64()
		if err != nil {
			w.logger.WarnContext(ctx, "audit counter unavailable", "event", "audit.login-cap.unavailable")
			return false, nil
		}
		if n > limit {
			target := "all"
			if key != "all" {
				target = network
				source = &network
			}
			body, _ := json.Marshal(struct {
				Suppressed  int64  `json:"suppressed"`
				WindowStart string `json:"windowStart"`
			}{n - limit, window.Format("2006-01-02T15:04:05.000Z")})
			err = w.db.SummarizeLoginRefusals(ctx, sqlcgen.SummarizeLoginRefusalsParams{At: now.Truncate(time.Millisecond), TargetLabel: target, Detail: body, SourceNetwork: source})
			if err != nil {
				return true, ErrAuditStorage
			}
			return true, nil
		}
		if key == "all" {
			return false, nil
		}
		key = "all"
		limit = 300
	}
}

func (w *Writer) LastSuccessfulLogin(ctx context.Context, adminID uuid.UUID) (*time.Time, error) {
	at, err := w.db.LastSuccessfulLogin(ctx, adminID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrAuditStorage
	}
	return &at, nil
}

// PruneAdminAudit applies the scheduled retention window to admin_audit_events.
func PruneAdminAudit(ctx context.Context, db sqlcgen.DBTX, now time.Time) (int64, error) {
	cutoff := now.UTC().Truncate(time.Millisecond).Add(-365 * 24 * time.Hour)
	n, err := sqlcgen.New(db).PruneAdminAudit(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune admin_audit_events: %w", err)
	}
	return n, nil
}
