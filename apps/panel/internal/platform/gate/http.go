package gate

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// bans and alerts are what the gates need from the outside.
type bans interface {
	Banned(ctx context.Context, ip string) (bool, error)
	Ban(ctx context.Context, ip string, ttl time.Duration) (bool, error)
	CountRequest(ctx context.Context, ip string) (LimitVerdict, error)
}

type alerts interface {
	Alert(text string)
}

// ClientOf reads who the client is off a request.
type ClientOf func(*http.Request) string

// Edge is the gates in front of everything.
type Edge struct {
	store         bans
	alerts        alerts
	cache         *banCache
	countries     []string
	banTTL        time.Duration
	clientOf      ClientOf
	logger        *slog.Logger
	routable      func(string) bool
	headers       func(http.ResponseWriter, *http.Request)
	onUnavailable func(http.ResponseWriter, *http.Request) bool
}

// EdgeOptions configures the gates.
type EdgeOptions struct {
	Store     bans
	Alerts    alerts
	Countries []string
	BanTTL    time.Duration
	ClientOf  ClientOf
	Routable  func(string) bool
	Logger    *slog.Logger
	Now       func() time.Time
	// Headers writes what every answer given here carries (the CORS ones).
	Headers       func(http.ResponseWriter, *http.Request)
	OnUnavailable func(http.ResponseWriter, *http.Request) bool
}

// NewEdge builds the gates.
func NewEdge(o EdgeOptions) *Edge {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	headers := o.Headers
	if headers == nil {
		headers = func(http.ResponseWriter, *http.Request) {}
	}
	return &Edge{
		headers:       headers,
		onUnavailable: o.OnUnavailable,
		store:         o.Store,
		alerts:        o.Alerts,
		cache:         newBanCache(now, o.BanTTL),
		countries:     o.Countries,
		banTTL:        o.BanTTL,
		clientOf:      o.ClientOf,
		routable:      o.Routable,
		logger:        o.Logger,
	}
}

// Wrap runs the gates, in the old hook's order: ban, trap, country, before next.
// isOwn says whether a request is served here. With Redis away such a request is
// refused 503 (Bk-2); one that goes on to the old backend passes, since its own
// hook still stands behind this one and behaves as it always did (rule 6).
func (e *Edge) Wrap(isOwn func(*http.Request) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The old backend's CORS hook answers OPTIONS before its gates, so a banned
		// address still gets its preflight (app.ts:263 before :309).
		if r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		ip := e.clientOf(r)
		banned, err := e.isBanned(r.Context(), ip)
		switch {
		case err != nil && isOwn(r):
			e.logger.Warn("gate: ban list unavailable", "err", err)
			e.headers(w, r)
			e.serveUnavailable(w, r)
			return
		case err != nil:
			e.logger.Warn("gate: ban list unavailable, passing on", "err", err)
		case banned:
			e.headers(w, r)
			httpjson.Write(w, http.StatusForbidden, map[string]any{"error": "FORBIDDEN"})
			return
		}

		if IsTrap(r.RequestURI) {
			e.trap(r.Context(), ip, r.RequestURI)
			e.headers(w, r)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(TrapBody))
			return
		}

		country, has := countryOf(r)
		if !CountryAllowed(e.countries, r.RequestURI, country, has) {
			e.headers(w, r)
			httpjson.Write(w, http.StatusForbidden, map[string]any{"error": "GEO_BLOCKED"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Limit is the global budget, on routes served here only: a request passed on to
// the old backend is counted there, and counting it here too would halve what the
// client gets (rule 6).
func (e *Edge) Limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.allowRequest(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

type budgetKey struct{}

// RouteLimits lets registered handlers apply the global budget after their
// on-request guards. Login, password and registration use their own counters.
func (e *Edge) RouteLimits(next http.Handler, registered func(*http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !registered(r) {
			if e.allowRequest(w, r) {
				next.ServeHTTP(w, r)
			}
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), budgetKey{}, e)))
	})
}

// CountRoute applies a standalone operator route's global rate limit.
// Other listeners already count requests in their outer middleware.
func CountRoute(w http.ResponseWriter, r *http.Request) bool {
	edge, ok := r.Context().Value(budgetKey{}).(*Edge)
	return !ok || edge.allowRequest(w, r)
}

// CountOperatorRead is for verified interactive sessions on list routes only.
// Alternate stores without a dedicated counter retain the original IP limit.
func CountOperatorRead(w http.ResponseWriter, r *http.Request, id string) bool {
	edge, _ := r.Context().Value(budgetKey{}).(*Edge)
	if edge == nil {
		return true
	}
	store, ok := edge.store.(interface {
		CountOperatorRead(context.Context, string) (LimitVerdict, error)
	})
	if !ok || id == "" || r.Method != http.MethodGet {
		return edge.allowRequest(w, r)
	}
	v, err := store.CountOperatorRead(r.Context(), id)
	return edge.applyVerdict(w, r, v, err, OperatorReadsPerMinute)
}

func (e *Edge) allowRequest(w http.ResponseWriter, r *http.Request) bool {
	v, err := e.store.CountRequest(r.Context(), e.clientOf(r))
	return e.applyVerdict(w, r, v, err, LimitPerMinute)
}

func (e *Edge) applyVerdict(w http.ResponseWriter, r *http.Request, v LimitVerdict, err error, limit int) bool {
	if err != nil {
		e.logger.Warn("gate: limit unavailable", "err", err)
		e.serveUnavailable(w, r)
		return false
	}
	h := w.Header()
	h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(v.Remaining))
	h.Set("X-RateLimit-Reset", strconv.Itoa(v.ResetSeconds))
	if !v.Allowed {
		h.Set("Retry-After", strconv.Itoa(v.ResetSeconds))
		httpjson.Write(w, http.StatusTooManyRequests, map[string]any{
			"error":             "RATE_LIMITED",
			"message":           "Rate limit exceeded, retry in " + RetryIn(v.TTL),
			"retryAfterSeconds": v.ResetSeconds,
		})
		return false
	}
	return true
}

func (e *Edge) isBanned(ctx context.Context, ip string) (bool, error) {
	if banned, known := e.cache.get(ip); known {
		return banned, nil
	}
	banned, err := e.store.Banned(ctx, ip)
	if err != nil {
		return false, fmt.Errorf("ban list: %w", err)
	}
	e.cache.set(ip, banned)
	return banned, nil
}

// trap bans only a public address: a non-routable one is somebody's whole range,
// or a forged header (security-gate.ts:146-154). The fake answer goes out whatever
// happens here, so a scanner learns nothing from a difference.
func (e *Edge) trap(ctx context.Context, ip, url string) {
	if !e.routable(ip) {
		return
	}
	first, err := e.store.Ban(ctx, ip, e.banTTL)
	if err != nil {
		e.logger.Warn("gate: trap could not ban", "err", err)
		return
	}
	e.cache.set(ip, true)
	if first {
		e.alerts.Alert(TrapAlert(ip, url, e.banTTL))
	}
}

// countryOf reads the header the way the old hook does: the first of the two that
// is present, an empty value included, and repeats joined as Node joins them.
func countryOf(r *http.Request) (string, bool) {
	for _, name := range []string{"Cf-Ipcountry", "X-Country-Code"} {
		if v, ok := r.Header[name]; ok {
			return strings.Join(v, ", "), true
		}
	}
	return "", false
}

func (e *Edge) serveUnavailable(w http.ResponseWriter, r *http.Request) {
	if e.onUnavailable != nil && e.onUnavailable(w, r) {
		return
	}
	httpjson.Write(w, http.StatusServiceUnavailable, map[string]any{
		"error":   "GATE_UNAVAILABLE",
		"message": "Gate check unavailable, try again",
	})
}
