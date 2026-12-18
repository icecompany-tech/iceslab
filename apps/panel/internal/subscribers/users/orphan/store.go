// Package orphan recovers missed membership work after access is revoked.
package orphan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/orphan/sqlcgen"
	"github.com/jackc/pgx/v5"
)

type database interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

const pageSize = 128

// Run uses the actual execution time of the cron. The day marker is independent
// of River job retention and commits only with the corresponding membership job.
func Run(ctx context.Context, db database, now time.Time, enqueue func(context.Context, pgx.Tx, uuid.UUID) error) (int, error) {
	day := now.UTC().Unix() / 86400
	var after *uuid.UUID
	total := 0
	for {
		var n, count int
		err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			q := sqlcgen.New(tx)
			if after == nil {
				// Keep yesterday's receipts for in-flight sweeps crossing UTC midnight.
				if err := q.PruneReceipts(ctx, day-1); err != nil {
					return fmt.Errorf("prune old orphan receipts: %w", err)
				}
			}
			rows, err := q.ReserveCandidates(ctx, sqlcgen.ReserveCandidatesParams{DayBucket: day, Earliest: now.Add(-24 * time.Hour), Latest: now.Add(-15 * time.Minute), AfterID: after, PageSize: pageSize})
			if err != nil {
				return fmt.Errorf("reserve orphan candidates: %w", err)
			}
			n = len(rows)
			for _, row := range rows {
				if row.Reserved {
					if err := enqueue(ctx, tx, row.ID); err != nil {
						return fmt.Errorf("enqueue orphan membership: %w", err)
					}
					count++
				}
			}
			if n > 0 {
				after = &rows[n-1].ID
			}
			return nil
		})
		if err != nil {
			return total, fmt.Errorf("reconcile recent orphan users: %w", err)
		}
		total += count
		if n < pageSize {
			return total, nil
		}
	}
}

// ReconcileCutover accepts only an explicit backlog from a single cutover.
// Each reservation commits with a normal membership job. The job carries the
// subscriber ID, so the worker rereads current grants when it runs.
func ReconcileCutover(ctx context.Context, db database, cutoverID uuid.UUID, userIDs []uuid.UUID, enqueue func(context.Context, pgx.Tx, uuid.UUID) error) (CutoverResult, error) {
	if enqueue == nil {
		return CutoverResult{}, errors.New("invalid cutover reconciliation batch")
	}
	if err := validateCutover(cutoverID, userIDs); err != nil {
		return CutoverResult{}, err
	}
	var result CutoverResult
	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).ReserveCutoverCandidates(ctx, sqlcgen.ReserveCutoverCandidatesParams{UserIds: userIDs, CutoverID: cutoverID})
		if err != nil {
			return fmt.Errorf("reserve cutover subscribers: %w", err)
		}
		result.Skipped = len(userIDs) - len(rows)
		for _, row := range rows {
			if !row.Reserved {
				result.AlreadyQueued++
				continue
			}
			if err := enqueue(ctx, tx, row.ID); err != nil {
				return fmt.Errorf("queue cutover membership: %w", err)
			}
			result.Queued++
		}
		return nil
	})
	if err != nil {
		return CutoverResult{}, fmt.Errorf("commit cutover reconciliation: %w", err)
	}
	return result, nil
}
