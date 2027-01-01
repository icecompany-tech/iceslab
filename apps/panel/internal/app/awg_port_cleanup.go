package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReconcileAWGPortCleanup recovers one pending withdrawal from durable state.
// Neither a cached ACK nor an operator-supplied proof can release a range.
func ReconcileAWGPortCleanup(ctx context.Context, pool *pgxpool.Pool, device, id uuid.UUID, withdrawal int64) (awgports.Status, error) {
	return reconcileAWGPortCleanup(ctx, pool, device, id, withdrawal, false)
}

// ReconcileAWGPortWithdrawal is the opt-in worker action. It may only
// close an installation identified by an already committed withdrawal.
func ReconcileAWGPortWithdrawal(ctx context.Context, pool *pgxpool.Pool, device, id uuid.UUID, withdrawal int64) (awgports.Status, error) {
	return reconcileAWGPortCleanup(ctx, pool, device, id, withdrawal, true)
}

func readPortWithdrawal(ctx context.Context, pool *pgxpool.Pool, device, id uuid.UUID, withdrawal int64) (awgports.Withdrawal, error) {
	var pending awgports.Withdrawal
	if pool == nil {
		return pending, awgports.ErrChanged
	}
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var e error
		pending, e = awgports.ReadWithdrawal(ctx, tx, device, id, withdrawal)
		if e != nil {
			return fmt.Errorf("read AWG port withdrawal: %w", e)
		}
		return nil
	})
	if err != nil {
		return pending, fmt.Errorf("begin AWG port withdrawal read: %w", err)
	}
	return pending, nil
}

func requestPortClosure(ctx context.Context, t *fleet.UserTransport, pending awgports.Withdrawal, version int64) error {
	p := pending.Publication
	if err := t.WithdrawPort(ctx, p.Proof.ExitNodeID, p.Generation, p.Installation, p.Request.ID, version, p.CleanupScope(), pending.Intent, pending.Leaf); err != nil {
		return fmt.Errorf("withdraw AWG port: %w", err)
	}
	return nil
}

// Only the installer that won the withdrawal CAS may request an early
// close. An ACK cannot substitute for a separate cleanup observation.
// Only a failed or uncertain delivery should prompt an early cleanup job.
func (a PreparedPort) closeUnconfirmed(ctx context.Context, pool *pgxpool.Pool) (retry bool) {
	r := a.publication.Request
	pending, err := readPortWithdrawal(ctx, pool, r.DeviceID, r.ID, 3)
	if err != nil || pending.Completed || pending.Publication != a.publication ||
		pending.Intent == [32]byte{} || pending.Intent != a.intent || pending.Leaf != a.leaf {
		return false
	}
	t := fleet.NewUserTransport(fleet.NewNodes(pool))
	defer t.CloseIdleConnections()
	return requestPortClosure(ctx, t, pending, 3) != nil
}

func reconcileAWGPortCleanup(ctx context.Context, pool *pgxpool.Pool, device, id uuid.UUID, withdrawal int64, write bool) (awgports.Status, error) {
	pending, err := readPortWithdrawal(ctx, pool, device, id, withdrawal)
	if err != nil {
		return awgports.Status{}, err
	}
	if pending.Completed {
		return awgports.Status{Status: "released", Version: withdrawal + 1}, nil
	}
	p, intent := pending.Publication, pending.Intent
	t := fleet.NewUserTransport(fleet.NewNodes(pool))
	defer t.CloseIdleConnections()
	// A withdrawal overtaking the first pin may read a completed receipt,
	// but it cannot authorize a kernel mutation with a missing intent.
	if write && intent != [32]byte{} {
		// A missing route, lost ACK or timeout says nothing about whether
		// cleanup completed. Reserve time for a separate, pinned observation.
		budget := portCommandBudget
		if until, ok := ctx.Deadline(); ok {
			budget = min(budget, time.Until(until)-portAttemptBudget)
		}
		command, cancel := context.WithTimeout(ctx, budget)
		_ = requestPortClosure(command, t, pending, withdrawal)
		cancel()
	}
	proof, verify, err := t.FetchPortCleanup(ctx, p.Proof.ExitNodeID, p.Generation, p.Installation, id, withdrawal, p.CleanupScope(), pending.Leaf)
	if write && withdrawal == 3 && intent == [32]byte{} && errors.Is(err, fleet.ErrPortPrepared) && verify != nil {
		// Persist only the missing withdrawal pin. A later pass must obtain a
		// separate receipt; this pass cannot write to the exit or free the slot.
		e := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			now, e := awgports.LockWithdrawal(ctx, tx, pending, withdrawal)
			if e != nil || now.Completed || now.Intent != [32]byte{} {
				return awgports.ErrChanged
			}
			if e = verify(ctx, fleet.NewNodes(tx)); e != nil {
				return e
			}
			return awgports.RecoverWithdrawalIntent(ctx, tx, p, proof.Intent)
		})
		if e != nil {
			return awgports.Status{}, fmt.Errorf("recover AWG port withdrawal intent: %w", e)
		}
		return awgports.Status{}, fleet.ErrPortPrepared
	}
	if err != nil {
		return awgports.Status{}, fmt.Errorf("fetch AWG port cleanup: %w", err)
	}
	if intent != [32]byte{} && intent != proof.Intent {
		return awgports.Status{}, awgports.ErrChanged
	}
	ack := awgports.CleanupReceipt{Reservation: id, Exit: p.Proof.ExitNodeID, Generation: p.Generation, Installation: p.Installation, Withdrawal: withdrawal, Intent: proof.Intent, Attempt: proof.Attempt, RecordSHA256: proof.Record}
	var status awgports.Status
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		current, err := awgports.LockWithdrawal(ctx, tx, pending, withdrawal)
		if err != nil {
			return fmt.Errorf("lock AWG port withdrawal: %w", err)
		}
		if current.Intent == [32]byte{} {
			if e := awgports.RecoverWithdrawalIntent(ctx, tx, p, proof.Intent); e != nil {
				return fmt.Errorf("recover AWG port cleanup intent: %w", e)
			}
		}
		var e error
		status, e = awgports.ConfirmCleanup(ctx, tx, p, ack)
		if e != nil {
			return fmt.Errorf("confirm AWG port cleanup: %w", e)
		}
		return verify(ctx, fleet.NewNodes(tx))
	})
	if err != nil {
		return awgports.Status{}, fmt.Errorf("commit AWG port cleanup: %w", err)
	}
	return status, nil
}
