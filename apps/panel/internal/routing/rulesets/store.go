package rulesets

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/rulesets/sqlcgen"
)

var ErrNotFound = errors.New("rule set not found")

type RuleSet struct {
	ID            uuid.UUID  `json:"id"`
	Name          string     `json:"name"`
	Kind          string     `json:"kind"`
	Source        string     `json:"source"`
	Entries       []string   `json:"entries"`
	URL           *string    `json:"url"`
	Count         int        `json:"count"`
	RefreshHours  int32      `json:"refreshHours"`
	LastCheckedAt *time.Time `json:"lastCheckedAt"`
	LastError     *string    `json:"lastError"`
	Revision      int32      `json:"revision"`
}

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func ruleSet(row sqlcgen.GetRuleSetRow) RuleSet {
	return RuleSet{
		ID: row.ID, Name: row.RuleName, Kind: map[string]string{"geoip": "ip", "geosite": "domain"}[row.Kind],
		Source: strings.TrimPrefix(row.SourceType, "rule-"), Entries: row.RuleEntries, Count: len(row.RuleEntries),
		URL: row.Url, RefreshHours: row.RefreshHours, LastCheckedAt: row.CheckedAt, LastError: row.Error, Revision: row.RuleRevision,
	}
}

func (s *Store) List(ctx context.Context) ([]RuleSet, error) {
	rows, err := sqlcgen.New(s.pool).ListRuleSets(ctx)
	if err != nil {
		return nil, fmt.Errorf("list rule sets: %w", err)
	}
	var out []RuleSet
	for _, row := range rows {
		out = append(out, ruleSet(sqlcgen.GetRuleSetRow(row)))
	}
	return out, nil
}

func (s *Store) Get(ctx context.Context, id uuid.UUID) (RuleSet, error) {
	row, err := sqlcgen.New(s.pool).GetRuleSet(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return RuleSet{}, ErrNotFound
	}
	if err != nil {
		return RuleSet{}, fmt.Errorf("read rule set: %w", err)
	}
	return ruleSet(row), nil
}

func (s *Store) Save(ctx context.Context, id *uuid.UUID, in Input) (RuleSet, error) {
	if in.Source == "url" && in.URL != nil {
		u, err := url.Parse(*in.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return RuleSet{}, fmt.Errorf("expected a public HTTPS list URL")
		}
	}
	kind := "geosite"
	if in.Kind == "ip" {
		kind = "geoip"
	}
	source := "rule-" + in.Source
	var rid uuid.UUID
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RuleSet{}, fmt.Errorf("begin rule set transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if id == nil {
		rid = uuid.New()
		// Node references use a stable key. The operator can rename the rule independently.
		key := "rs-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:26]
		err = sqlcgen.New(tx).CreateRuleSet(ctx, sqlcgen.CreateRuleSetParams{
			ID: rid, Name: key, DisplayName: in.Name, Kind: kind, SourceType: source,
			RuleEntries: in.Entries, Url: in.URL, Hours: in.RefreshHours,
		})
	} else {
		rid = *id
		tag := in.ExpectedRevision
		if tag == nil {
			return RuleSet{}, fmt.Errorf("expectedRevision is required")
		}
		var n int64
		n, err = sqlcgen.New(tx).UpdateRuleSet(ctx, sqlcgen.UpdateRuleSetParams{
			ID: rid, DisplayName: in.Name, RuleEntries: in.Entries,
			Url: in.URL, Hours: in.RefreshHours, RuleRevision: *tag,
		})
		if err == nil && n == 0 {
			return RuleSet{}, ErrNotFound
		}
	}
	if err != nil {
		return RuleSet{}, fmt.Errorf("write rule set: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return RuleSet{}, fmt.Errorf("commit rule set: %w", err)
	}
	return s.Get(ctx, rid)
}

func (s *Store) Delete(ctx context.Context, id uuid.UUID) error {
	c, err := sqlcgen.New(s.pool).DeleteRuleSet(ctx, id)
	if err != nil {
		return fmt.Errorf("delete rule set: %w", err)
	}
	if c == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) Refresh(ctx context.Context, id uuid.UUID) (RuleSet, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RuleSet{}, fmt.Errorf("begin rule set refresh: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	n, err := sqlcgen.New(tx).MarkRuleSetChecking(ctx, id)
	if err != nil {
		return RuleSet{}, fmt.Errorf("mark rule set checking: %w", err)
	}
	if n == 0 {
		return RuleSet{}, ErrNotFound
	}
	if err = geosets.EnqueueFetch(ctx, s.pool, tx, id); err != nil {
		return RuleSet{}, fmt.Errorf("enqueue rule set refresh: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return RuleSet{}, fmt.Errorf("commit rule set refresh: %w", err)
	}
	return s.Get(ctx, id)
}
