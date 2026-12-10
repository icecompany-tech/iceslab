package contract

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/sqlcgen"
)

type store struct{ queries *sqlcgen.Queries }

// NewUsage reads Metering's history table.
func NewUsage(pool *pgxpool.Pool) *Usage { return &Usage{store: &store{queries: sqlcgen.New(pool)}} }

func (s *store) days(ctx context.Context, user uuid.UUID, start, end string) ([]UsageDay, error) {
	rows, err := s.queries.UsageDays(ctx, sqlcgen.UsageDaysParams{UserID: user, StartDay: start, EndDay: end})
	if err != nil {
		return nil, fmt.Errorf("usage days: %w", err)
	}
	out := make([]UsageDay, 0, len(rows))
	for _, r := range rows {
		out = append(out, UsageDay{Day: r.Day, NodeID: r.NodeID, BytesIn: r.BytesIn, BytesOut: r.BytesOut})
	}
	return out, nil
}

// NewTraffic reads the users' traffic rows.
func NewTraffic(db sqlcgen.DBTX) *TrafficRows {
	return &TrafficRows{store: &store{queries: sqlcgen.New(db)}}
}

func (s *store) trafficOf(ctx context.Context, users []uuid.UUID) (map[uuid.UUID]Traffic, error) {
	rows, err := s.queries.TrafficOf(ctx, users)
	if err != nil {
		return nil, fmt.Errorf("traffic: %w", err)
	}
	out := make(map[uuid.UUID]Traffic, len(rows))
	for _, r := range rows {
		out[r.UserID] = Traffic{
			UsedBytes: r.UsedTrafficBytes, LifetimeBytes: r.LifetimeTrafficBytes, LastResetAt: r.LastTrafficResetAt,
			OnlineAt: r.OnlineAt, FirstConnectedAt: r.FirstConnectedAt, LastNodeID: r.LastConnectedNodeID,
		}
	}
	return out, nil
}

// EnsureUserTraffic creates the empty usage row in the subscriber creation transaction.
func EnsureUserTraffic(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := sqlcgen.New(tx).EnsureTrafficRow(ctx, id); err != nil {
		return fmt.Errorf("initialize subscriber traffic: %w", err)
	}
	return nil
}

// ResetTraffic returns the usage before clearing the current window. Callers
// hold the user row lock and supply a transaction shared with their effects.
func ResetTraffic(ctx context.Context, tx pgx.Tx, userID uuid.UUID, at time.Time) (int64, error) {
	q := sqlcgen.New(tx)
	if err := q.EnsureTrafficRow(ctx, userID); err != nil {
		return 0, fmt.Errorf("ensure user traffic row: %w", err)
	}
	// A new statement can see a concurrent collector insert which won the
	// unique-key race above. Lock the row before reading its current usage.
	previous, err := q.LockTrafficUsedBytes(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("lock user traffic usage: %w", err)
	}
	if err := q.ClearTrafficUsage(ctx, sqlcgen.ClearTrafficUsageParams{UserID: userID, ResetAt: at}); err != nil {
		return 0, fmt.Errorf("clear user traffic usage: %w", err)
	}
	return previous, nil
}
