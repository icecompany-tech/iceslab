package contract

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract/sqlcgen"
)

type store struct{ queries *sqlcgen.Queries }

// NewFetches reads Delivery's history.
func NewFetches(pool *pgxpool.Pool) *Fetches {
	return &Fetches{store: &store{queries: sqlcgen.New(pool)}}
}

func (s *store) fetches(ctx context.Context, users []uuid.UUID, at time.Time) (map[uuid.UUID]Fetch, error) {
	rows, err := s.queries.Fetches(ctx, sqlcgen.FetchesParams{After: at, UserIds: users})
	if err != nil {
		return nil, fmt.Errorf("fetches: %w", err)
	}
	out := make(map[uuid.UUID]Fetch, len(rows))
	for _, r := range rows {
		out[r.UserID] = Fetch{After: r.After, Ever: r.Ever}
	}
	return out, nil
}

// NewRequests reads Delivery's history and rules.
func NewRequests(pool *pgxpool.Pool) *Requests {
	return &Requests{store: &store{queries: sqlcgen.New(pool)}}
}

func (s *store) lastRequest(ctx context.Context, user uuid.UUID) (*Request, error) {
	rows, err := s.queries.LastRequest(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("last request: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &Request{UserAgent: rows[0].UserAgent, RequestedAt: rows[0].RequestedAt}, nil
}

func (s *store) rules(ctx context.Context) ([]RuleRow, error) {
	rows, err := s.queries.EnabledRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("rules: %w", err)
	}
	out := make([]RuleRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, RuleRow{Name: r.Name, Pattern: r.UaPattern, Format: r.Format, TemplateName: r.TemplateName})
	}
	return out, nil
}
