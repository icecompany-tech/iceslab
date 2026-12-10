package hostcreate

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
	"github.com/jackc/pgx/v5"
)

// Delete removes the listener binding only when no other host uses it.
func (w *Writer) Delete(ctx context.Context, id uuid.UUID, raw string) error {
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		row, err := q.LockHostForRemoval(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return missing("Host", raw)
		}
		if err != nil {
			return fmt.Errorf("lock host for removal: %w", err)
		}
		if err = q.RemoveHost(ctx, id); err != nil {
			return fmt.Errorf("remove host: %w", err)
		}
		if err = q.RemoveEmptyHostBinding(ctx, row.BindingID); err != nil {
			return fmt.Errorf("remove unused binding: %w", err)
		}
		if err = w.deps.EnqueueInboundSync(ctx, tx, row.NodeID); err != nil {
			return fmt.Errorf("schedule host removal: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete host: %w", err)
	}
	return nil
}
