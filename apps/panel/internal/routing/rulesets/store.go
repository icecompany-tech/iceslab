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

func (s *Store) List(ctx context.Context) ([]RuleSet, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,rule_name,kind,source_type,rule_entries,url,COALESCE(refresh_hours,24),checked_at,error,rule_revision FROM geo_sets WHERE rule_name IS NOT NULL ORDER BY rule_name,id`)
	if err != nil {
		return nil, fmt.Errorf("list rule sets: %w", err)
	}
	defer rows.Close()
	var out []RuleSet
	for rows.Next() {
		var r RuleSet
		var source string
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &source, &r.Entries, &r.URL, &r.RefreshHours, &r.LastCheckedAt, &r.LastError, &r.Revision); err != nil {
			return nil, fmt.Errorf("scan rule set: %w", err)
		}
		r.Source = strings.TrimPrefix(source, "rule-")
		r.Kind = map[string]string{"geoip": "ip", "geosite": "domain"}[r.Kind]
		r.Count = len(r.Entries)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil { return nil, fmt.Errorf("iterate rule sets: %w", err) }
	return out, nil
}

func (s *Store) Get(ctx context.Context, id uuid.UUID) (RuleSet, error) {
	var r RuleSet
	var source, kind string
	err := s.pool.QueryRow(ctx, `SELECT id,rule_name,kind,source_type,rule_entries,url,COALESCE(refresh_hours,24),checked_at,error,rule_revision FROM geo_sets WHERE id=$1 AND rule_name IS NOT NULL`, id).Scan(&r.ID, &r.Name, &kind, &source, &r.Entries, &r.URL, &r.RefreshHours, &r.LastCheckedAt, &r.LastError, &r.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return RuleSet{}, ErrNotFound
	}
	if err != nil {
		return RuleSet{}, fmt.Errorf("read rule set: %w", err)
	}
	r.Kind = map[string]string{"geoip": "ip", "geosite": "domain"}[kind]
	r.Source = strings.TrimPrefix(source, "rule-")
	r.Count = len(r.Entries)
	return r, nil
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
		_, err = tx.Exec(ctx, `INSERT INTO geo_sets(id,name,kind,source_type,rule_name,rule_entries,url,refresh_hours,rule_revision,status,updated_at) VALUES($1,$2,$3,$4,$2,$5,$6,$7,1,'verified',now())`, rid, in.Name, kind, source, in.Entries, in.URL, in.RefreshHours)
	} else {
		rid = *id
		tag := in.ExpectedRevision
		if tag == nil {
			return RuleSet{}, fmt.Errorf("expectedRevision is required")
		}
		var n int64
		err = tx.QueryRow(ctx, `UPDATE geo_sets SET rule_entries=$2,url=$3,refresh_hours=$4,rule_revision=rule_revision+1,updated_at=now() WHERE id=$1 AND rule_name IS NOT NULL AND rule_revision=$5 RETURNING 1`, rid, in.Entries, in.URL, in.RefreshHours, *tag).Scan(&n)
		if errors.Is(err, pgx.ErrNoRows) {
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
	c, err := s.pool.Exec(ctx, `DELETE FROM geo_sets WHERE id=$1 AND rule_name IS NOT NULL`, id)
	if err != nil {
		return fmt.Errorf("delete rule set: %w", err)
	}
	if c.RowsAffected() == 0 {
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
	if _, err = tx.Exec(ctx, `UPDATE geo_sets SET status='checking',updated_at=now() WHERE id=$1 AND rule_name IS NOT NULL`, id); err != nil {
		return RuleSet{}, fmt.Errorf("mark rule set checking: %w", err)
	}
	if err = geosets.EnqueueFetch(ctx, s.pool, tx, id); err != nil {
		return RuleSet{}, fmt.Errorf("enqueue rule set refresh: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return RuleSet{}, fmt.Errorf("commit rule set refresh: %w", err)
	}
	return s.Get(ctx, id)
}
