package orphan

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/orphan/sqlcgen"
)

const MaxCutoverSubscribers = 100

type CutoverResult struct {
	Queued        int `json:"queued"`
	AlreadyQueued int `json:"alreadyQueued"`
	Skipped       int `json:"skipped"`
}

// ReconcileCutover accepts only an explicit backlog from a single cutover.
// Each reservation commits with a normal membership job. The job carries the
// subscriber ID, so the worker rereads current grants when it runs.
func ReconcileCutover(ctx context.Context, db database, cutoverID uuid.UUID, userIDs []uuid.UUID, enqueue func(context.Context, pgx.Tx, uuid.UUID) error) (CutoverResult, error) {
	if cutoverID == uuid.Nil || len(userIDs) == 0 || len(userIDs) > MaxCutoverSubscribers || enqueue == nil {
		return CutoverResult{}, errors.New("invalid cutover reconciliation batch")
	}
	seen := make(map[uuid.UUID]struct{}, len(userIDs))
	for _, id := range userIDs {
		if _, duplicate := seen[id]; id == uuid.Nil || duplicate {
			return CutoverResult{}, errors.New("invalid or duplicate cutover subscriber UUID")
		}
		seen[id] = struct{}{}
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
