package cascades

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

// DeleteEffects contains the post-delete work which must be committed with the
// cascade removal. Keeping it as a port prevents a deleted cascade from leaving
// its member nodes with stale inbound configuration.
type DeleteEffects interface {
	EnqueueInboundSync(context.Context, cascadeTx, uuid.UUID) error
}

// DeleteWriter removes a cascade and schedules every node which could have
// rendered one of its links. Foreign keys remove the dependent topology rows.
type DeleteWriter struct {
	db      *cascadePool
	effects DeleteEffects
}

func NewDeleteWriter(db *cascadePool, effects DeleteEffects) *DeleteWriter {
	return &DeleteWriter{db: db, effects: effects}
}

type DirectionInUseError struct{ Policies []string }

func (e *DirectionInUseError) Error() string {
	return fmt.Sprintf("cascade direction is used by node policies: %v", e.Policies)
}

func (w *DeleteWriter) Delete(ctx context.Context, id uuid.UUID) error {
	if w == nil || w.db == nil || id == uuid.Nil {
		return errors.New("invalid cascade delete request")
	}
	if err := beginCascadeTx(ctx, w.db, func(tx cascadeTx) error {
		q := sqlcgen.New(tx)
		// Serialize with topology edits before reading the nodes to resync.
		if _, err := q.LockCascade(ctx, id); cascadeNoRows(err) {
			return ErrNoRow
		} else if err != nil {
			return fmt.Errorf("lock cascade: %w", err)
		}
		policies, err := q.CascadePolicyReferences(ctx, id)
		if err != nil {
			return fmt.Errorf("read cascade policy references: %w", err)
		}
		if len(policies) > 0 {
			return &DirectionInUseError{Policies: policies}
		}

		members, err := q.CascadeDeleteMemberIDs(ctx, id)
		if err != nil {
			return fmt.Errorf("read cascade members: %w", err)
		}
		sort.Slice(members, func(i, j int) bool { return members[i].String() < members[j].String() })

		// Keep revisioned GRE tombstones even after the public cascade is gone.
		if err := q.WithdrawCascadeGRE(ctx, id); err != nil {
			return fmt.Errorf("withdraw cascade GRE links: %w", err)
		}
		if _, err := q.DeleteCascade(ctx, id); cascadeNoRows(err) {
			return ErrNoRow
		} else if err != nil {
			return fmt.Errorf("delete cascade: %w", err)
		}
		if w.effects != nil {
			for _, node := range members {
				if err := w.effects.EnqueueInboundSync(ctx, tx, node); err != nil {
					return fmt.Errorf("enqueue cascade inbound sync: %w", err)
				}
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("delete cascade transaction: %w", err)
	}
	return nil
}
