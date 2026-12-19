package app

import (
	"context"
	"fmt"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/jackc/pgx/v5"
	"time"
)

func (r *standScheduleRuntime) pollHealth(ctx context.Context, n contract.PollNode) error {
	transport, err := contract.NewInboundTransport(ctx, r.nodes, n.ID, n.Address)
	if err != nil {
		return r.recordHealth(ctx, n, nil, err)
	}
	health, err := transport.PollHealth(ctx, n.ID)
	transport.CloseIdleConnections()
	if err != nil {
		return r.recordHealth(ctx, n, nil, err)
	}
	return r.recordHealth(ctx, n, &health, nil)
}
func (r *standScheduleRuntime) recordHealth(ctx context.Context, n contract.PollNode, h *contract.PollHealth, failure error) error {
	when := time.Now().UTC().Truncate(time.Millisecond)
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin health record: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	changed, err := contract.RecordPollHealth(ctx, tx, n, h, failure, when)
	if err != nil {
		return fmt.Errorf("record health: %w", err)
	}
	if !changed {
		return nil
	}
	to := "unreachable"
	if h != nil {
		to = h.State(n.ChainExpected)
	}
	if to != n.Status {
		if err := r.writers.notifications.EnqueueNodeStatusChanged(ctx, tx, n.ID, n.Status, to); err != nil {
			return fmt.Errorf("queue node status notification: %w", err)
		}
	}
	if h != nil {
		if core, total, increased := n.RestartIncreased(*h); increased {
			if err := r.writers.notifications.EnqueueNodeRestartAlert(ctx, tx, n.ID, core, total); err != nil {
				return fmt.Errorf("queue node restart notification: %w", err)
			}
		}
	}
	if h != nil {
		switch {
		case n.DesiredRevision > n.AppliedRevision:
			err = r.writers.nodes.EnqueueExistingInboundSync(ctx, tx, n.ID, n.DesiredRevision)
		case to != n.Status || h.GeoRestorePending:
			// A restart between polls can lose Geo files without a status change.
			// A recovered agent may have lost its files even though the old
			// revision was acknowledged. A new intent forces one complete push.
			err = r.writers.nodes.EnqueueInboundSync(ctx, tx, n.ID)
		}
		if err != nil {
			return fmt.Errorf("schedule reachable node configuration: %w", err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit health record: %w", err)
	}
	return nil
}
