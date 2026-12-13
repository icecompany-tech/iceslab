package cascades

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DeleteEffects contains the post-delete work which must be committed with the
// cascade removal. Keeping it as a port prevents a deleted cascade from leaving
// its member nodes with stale inbound configuration.
type DeleteEffects interface {
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

// DeleteWriter removes a cascade and schedules every node which could have
// rendered one of its links. Foreign keys remove the dependent topology rows.
type DeleteWriter struct {
	db      *pgxpool.Pool
	effects DeleteEffects
}

func NewDeleteWriter(db *pgxpool.Pool, effects DeleteEffects) *DeleteWriter {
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
	if err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Serialize with topology edits before reading the nodes to resync.
		var locked uuid.UUID
		if err := tx.QueryRow(ctx, "SELECT id FROM cascades WHERE id=$1 FOR UPDATE", id).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRow
		} else if err != nil {
			return fmt.Errorf("lock cascade: %w", err)
		}
		var policies []string
		rows, err := tx.Query(ctx, `
			SELECT DISTINCT p.name
			FROM node_policy_rules r
			JOIN node_policies p ON p.id = r.policy_id
			JOIN cascade_directions d ON d.id = r.action_direction_id
			WHERE d.cascade_id = $1
			ORDER BY p.name`, id)
		if err != nil {
			return fmt.Errorf("read cascade policy references: %w", err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return fmt.Errorf("read cascade policy reference: %w", err)
			}
			policies = append(policies, name)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("read cascade policy references: %w", err)
		}
		rows.Close()
		if len(policies) > 0 {
			return &DirectionInUseError{Policies: policies}
		}

		rows, err = tx.Query(ctx, `
			SELECT node_id FROM cascade_hops WHERE cascade_id = $1
			UNION SELECT n.node_id FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id = p.id WHERE p.cascade_id = $1
			UNION SELECT n.node_id FROM cascade_directions d JOIN cascade_direction_nodes n ON n.direction_id = d.id WHERE d.cascade_id = $1
			UNION SELECT from_node_id FROM cascade_tunnels WHERE cascade_id = $1
			UNION SELECT to_node_id FROM cascade_tunnels WHERE cascade_id = $1`, id)
		if err != nil {
			return fmt.Errorf("read cascade members: %w", err)
		}
		members := make([]uuid.UUID, 0, 8)
		for rows.Next() {
			var node uuid.UUID
			if err := rows.Scan(&node); err != nil {
				rows.Close()
				return fmt.Errorf("read cascade member: %w", err)
			}
			members = append(members, node)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("read cascade members: %w", err)
		}
		rows.Close()
		sort.Slice(members, func(i, j int) bool { return members[i].String() < members[j].String() })

		var deleted uuid.UUID
		if err := tx.QueryRow(ctx, `DELETE FROM cascades WHERE id = $1 RETURNING id`, id).Scan(&deleted); errors.Is(err, pgx.ErrNoRows) {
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
