package torrents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/overview/sqlcgen"
	audit "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	samples "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/observations/sqlcgen"
	settings "github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings/policy/sqlcgen"
	subs "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/insights/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

const policyKey = "torrentRecordingPolicy"

type Service struct {
	db    *pgxpool.Pool
	cache *redis.Client
	clock kernel.Clock
}

func New(db *pgxpool.Pool, cache *redis.Client, clock kernel.Clock) *Service {
	return &Service{db, cache, clock}
}
func getPolicy(ctx context.Context, db settings.DBTX) (Policy, time.Time, error) {
	rows, e := settings.New(db).Policy(ctx, policyKey)
	if e != nil {
		return Policy{}, time.Time{}, fmt.Errorf("read recording policy: %w", e)
	}
	if len(rows) == 0 {
		return defaultPolicy(), time.Time{}, nil
	}
	p, err := savedPolicy(rows[0].Value)
	return p, rows[0].UpdatedAt.UTC().Truncate(time.Millisecond), err
}

// LoadPolicy exposes the scheduler's read-only snapshot of the recording
// policy. Callers that perform observations must use this value inside their
// own transaction when they need a single decision snapshot.
func LoadPolicy(ctx context.Context, db settings.DBTX) (Policy, time.Time, error) {
	return getPolicy(ctx, db)
}
func (s *Service) save(ctx context.Context, input Policy, confirm bool) (bool, error) {
	blocked := false
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := settings.New(tx)
		defaults, err := json.Marshal(defaultPolicy())
		if err != nil {
			return fmt.Errorf("encode default recording policy: %w", err)
		}
		if err = q.CreatePolicy(ctx, settings.CreatePolicyParams{Key: policyKey, Value: defaults}); err != nil {
			return fmt.Errorf("create recording policy: %w", err)
		}
		current, err := q.LockPolicy(ctx, policyKey)
		if err != nil {
			return fmt.Errorf("lock recording policy: %w", err)
		}
		previous, err := savedPolicy(current)
		if err != nil {
			return err
		}
		if !confirm && confirmationRequired(previous, input) {
			blocked = true
			return nil
		}
		changed := changes(previous, input)
		if len(changed) == 0 {
			return nil
		}
		raw, err := json.Marshal(input)
		if err != nil {
			return fmt.Errorf("encode recording policy: %w", err)
		}
		if err = q.UpdatePolicy(ctx, settings.UpdatePolicyParams{Key: policyKey, Value: raw}); err != nil {
			return fmt.Errorf("save recording policy: %w", err)
		}
		principal, ok := kernel.ActingPrincipal(ctx)
		if !ok || principal.Token != nil {
			return errors.New("missing operator session")
		}
		id, err := uuid.Parse(principal.AdminID)
		if err != nil {
			return errors.New("missing audit actor")
		}
		detail, err := json.Marshal(map[string]any{"changed": changed})
		if err != nil {
			return fmt.Errorf("encode changed fields: %w", err)
		}
		recorder := audit.NewWriter(tx, s.cache, s.clock, nil)
		if err = recorder.Record(ctx, audit.Entry{Action: "settings.update", Actor: audit.Party{Kind: "admin", ID: &id, Label: principal.AdminLabel}, Target: audit.Party{Kind: "settings", Label: "BitTorrent"}, Outcome: "ok", Detail: detail}); err != nil {
			return fmt.Errorf("record recording policy change: %w", err)
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("replace recording policy: %w", err)
	}
	return blocked, nil
}

type attemptsFilter struct {
	days, limit, offset int
	disabled            bool
	search              string
}
type coverage struct {
	TotalNodes     int `json:"totalNodes"`
	ReportingNodes int `json:"reportingNodes"`
	PartialNodes   int `json:"partialNodes"`
}
type attempts struct {
	Rows     json.RawMessage  `json:"rows"`
	Total    int64            `json:"total"`
	Counts   map[string]int64 `json:"counts"`
	Coverage coverage         `json:"coverage"`
}

func (s *Service) attempts(ctx context.Context, f attemptsFilter) (attempts, error) {
	var result attempts
	var keys []string
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		policy, version, err := getPolicy(ctx, tx)
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC()
		since := now.AddDate(0, 0, -min(f.days, policy.RetentionDays))
		start := now.Add(-time.Duration(policy.WindowHours) * time.Hour)
		if version.After(start) {
			start = version
		}
		q := samples.New(tx)
		ids, err := q.SampleUsers(ctx, since)
		if err != nil {
			return fmt.Errorf("resolve sampled subjects: %w", err)
		}
		users, err := subs.New(tx).LiveNames(ctx, ids)
		if err != nil {
			return fmt.Errorf("read observation users: %w", err)
		}
		nodes, err := fleet.New(tx).Nodes(ctx)
		if err != nil {
			return fmt.Errorf("read observation nodes: %w", err)
		}
		p := samples.AttemptsParams{Since: since, WindowStart: start, Threshold: int32(policy.Threshold), Search: f.search, DisabledOnly: f.disabled, Skip: int32(f.offset), Take: int32(f.limit)}
		for _, u := range users {
			p.Users = append(p.Users, u.ID)
			p.Usernames = append(p.Usernames, u.Username)
			p.DisabledFlags = append(p.DisabledFlags, u.Status == "disabled")
		}
		for _, n := range nodes {
			p.Nodes = append(p.Nodes, n.ID)
			p.NodeNames = append(p.NodeNames, n.Name)
			if policy.Recording {
				keys = append(keys, "torrent:coverage:"+n.ID.String())
			}
		}
		row, err := q.Attempts(ctx, p)
		if err != nil {
			return fmt.Errorf("read recorded attempts: %w", err)
		}
		result = attempts{Rows: row.Rows, Total: row.Total, Counts: map[string]int64{"all": row.AllRows, "disabled": row.DisabledRows}, Coverage: coverage{TotalNodes: len(nodes)}}
		return nil
	})
	if err != nil {
		return attempts{}, fmt.Errorf("read torrent observations: %w", err)
	}
	if len(keys) > 0 {
		if s.cache == nil {
			return attempts{}, errors.New("observation coverage unavailable")
		}
		live, err := s.cache.MGet(ctx, keys...).Result()
		if err != nil {
			return attempts{}, fmt.Errorf("read observation coverage: %w", err)
		}
		for _, v := range live {
			switch v {
			case "1":
				result.Coverage.ReportingNodes++
			case "partial":
				result.Coverage.PartialNodes++
			}
		}
	}
	return result, nil
}
