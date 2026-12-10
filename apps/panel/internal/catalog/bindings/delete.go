package bindings

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings/sqlcgen"
)

// DeleteEffects contains the mandatory side effect of removing a binding.
// It runs in the same transaction as the row delete.
type DeleteEffects interface {
	EnqueueBindingDeleted(context.Context, pgx.Tx, uuid.UUID, uuid.UUID, uuid.UUID) error
}

// DeleteWriter removes a binding and schedules the affected node for sync.
type DeleteWriter struct {
	pool    *pgxpool.Pool
	effects DeleteEffects
}

func NewDeleteWriter(pool *pgxpool.Pool, effects DeleteEffects) *DeleteWriter {
	return &DeleteWriter{pool: pool, effects: effects}
}

func (w *DeleteWriter) Delete(ctx context.Context, id uuid.UUID) error {
	if w == nil || w.pool == nil || w.effects == nil {
		return errors.New("binding deletion is not configured")
	}
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		row, err := sqlcgen.New(tx).DeleteBinding(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRow
		}
		if err != nil {
			return fmt.Errorf("delete binding row: %w", err)
		}
		if err := w.effects.EnqueueBindingDeleted(ctx, tx, row.ID, row.ProfileID, row.NodeID); err != nil {
			return fmt.Errorf("schedule binding deletion: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete binding: %w", err)
	}
	return nil
}
