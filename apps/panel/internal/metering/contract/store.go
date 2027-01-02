package contract

import (
	"context"
	"errors"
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

// ImportUsage transfers exact counters for a staged subscriber before first
// admission, with no local traffic evidence. The caller must use Read
// Committed so the check after the locks sees an earlier collector's commit.
// Match reset's lock order: subscriber before usage. When combining this with
// subscriber edits, take their membership lock first. Connection metadata is
// outside the transfer.
func ImportUsage(ctx context.Context, tx pgx.Tx, in UsageTransfer) (bool, error) {
	if tx == nil || !in.valid(time.Now()) {
		return false, ErrUsageConflict
	}

	q := sqlcgen.New(tx)
	_, err := q.LockMigrationUsageUser(ctx, sqlcgen.LockMigrationUsageUserParams{
		UserID: in.UserID, SourceID: in.SourceID, LimitBytes: in.LimitBytes, Strategy: in.Strategy,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrUsageConflict
	}
	if err != nil {
		return false, fmt.Errorf("lock migration usage subscriber: %w", err)
	}

	row, err := q.LockMigrationUsage(ctx, in.UserID)
	absent := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !absent {
		return false, fmt.Errorf("lock migration usage: %w", err)
	}
	blocked, err := q.MigrationUsageHasLocalTraffic(ctx, in.UserID)
	if err != nil {
		return false, fmt.Errorf("check local traffic before usage import: %w", err)
	}
	if blocked {
		return false, ErrUsageConflict
	}
	var current MigrationUsage
	if !absent {
		current = MigrationUsage{UsedBytes: row.UsedTrafficBytes, LifetimeBytes: row.LifetimeTrafficBytes, LastResetAt: row.LastTrafficResetAt}
	}
	if current.equal(in.After) {
		return false, nil
	}
	if !current.equal(in.Before) {
		return false, ErrUsageConflict
	}

	after := in.After
	var affected int64
	if absent {
		affected, err = q.InsertMigrationUsage(ctx, sqlcgen.InsertMigrationUsageParams{
			UserID: in.UserID, UsedBytes: after.UsedBytes, LifetimeBytes: after.LifetimeBytes, LastResetAt: after.LastResetAt,
		})
	} else {
		affected, err = q.UpdateMigrationUsage(ctx, sqlcgen.UpdateMigrationUsageParams{
			UserID: in.UserID, UsedBytes: after.UsedBytes, LifetimeBytes: after.LifetimeBytes, LastResetAt: after.LastResetAt,
		})
	}
	if err != nil {
		return false, fmt.Errorf("write migration usage: %w", err)
	}
	if affected != 1 {
		return false, ErrUsageConflict
	}
	return true, nil
}

// PruneMinuteTraffic applies the scheduled retention window to node_minute_traffic.
func PruneMinuteTraffic(ctx context.Context, db sqlcgen.DBTX, now time.Time) (int64, error) {
	cutoff := now.UTC().Truncate(time.Millisecond).Add(-1 * 24 * time.Hour)
	n, err := sqlcgen.New(db).PruneMinuteTraffic(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune node_minute_traffic: %w", err)
	}
	return n, nil
}

// PruneNodeUserUsage applies the scheduled retention window to node_user_usage_history.
func PruneNodeUserUsage(ctx context.Context, db sqlcgen.DBTX, now time.Time) (int64, error) {
	cutoff := now.UTC().Truncate(time.Millisecond).Add(-180 * 24 * time.Hour)
	n, err := sqlcgen.New(db).PruneNodeUserUsage(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune node_user_usage_history: %w", err)
	}
	return n, nil
}

// PruneNodeUsage applies the scheduled retention window to node_usage_history.
func PruneNodeUsage(ctx context.Context, db sqlcgen.DBTX, now time.Time) (int64, error) {
	cutoff := now.UTC().Truncate(time.Millisecond).Add(-800 * 24 * time.Hour)
	n, err := sqlcgen.New(db).PruneNodeUsage(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune node_usage_history: %w", err)
	}
	return n, nil
}

// ForgetErasedUserSnapshots removes counters without a user foreign key. The caller
// holds the selected user rows for deletion in this same transaction.
func ForgetErasedUserSnapshots(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	if err := sqlcgen.New(tx).ForgetErasedUserSnapshots(ctx, ids); err != nil {
		return fmt.Errorf("erase traffic snapshots: %w", err)
	}
	return nil
}
