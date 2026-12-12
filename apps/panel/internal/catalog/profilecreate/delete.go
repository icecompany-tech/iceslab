package profilecreate

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate/sqlcgen"
)

// DeleteEffects are the durable per-node effects required after a profile is
// removed. They run in the same transaction as the profile delete.
type DeleteEffects interface {
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

// DeleteWriter removes a profile and schedules every affected node for an
// inbound rebuild before the transaction can commit.
type DeleteWriter struct {
	pool    *pgxpool.Pool
	effects DeleteEffects
}

func NewDeleteWriter(pool *pgxpool.Pool, effects DeleteEffects) *DeleteWriter {
	return &DeleteWriter{pool: pool, effects: effects}
}

var ErrProfileNotFound = errors.New("profile not found")

func (w *DeleteWriter) Delete(ctx context.Context, id uuid.UUID) error {
	if w == nil || w.pool == nil || w.effects == nil {
		return errors.New("profile deletion is not configured")
	}
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if _, err := q.LockProfile(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return ErrProfileNotFound
		} else if err != nil {
			return fmt.Errorf("lock profile: %w", err)
		}
		nodes, err := q.ProfileBindingNodes(ctx, id)
		if err != nil {
			return fmt.Errorf("read profile bindings: %w", err)
		}
		if _, err = q.DeleteProfile(ctx, id); err != nil {
			return fmt.Errorf("delete profile: %w", err)
		}
		for _, node := range nodes {
			if err = w.effects.EnqueueInboundSync(ctx, tx, node); err != nil {
				return fmt.Errorf("enqueue profile deletion sync: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete profile: %w", err)
	}
	return nil
}
