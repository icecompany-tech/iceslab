package users

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

type LimitReason string

const (
	LimitExpired LimitReason = "expired"
	LimitTraffic LimitReason = "limited"
)

type LimitCandidate struct {
	ID       uuid.UUID
	Username string
	Reason   LimitReason
}

// ListLimitCandidates returns hints only. Expiration also applies to users
// without any traffic row. A zero quota requires an existing traffic row.
func (w *UserWriter) ListLimitCandidates(ctx context.Context, at time.Time) ([]LimitCandidate, error) {
	var out []LimitCandidate
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).LimitCandidates(ctx, at)
		if err != nil {
			return fmt.Errorf("list subscriber limit candidates: %w", err)
		}
		for _, x := range rows {
			if x.Expired {
				out = append(out, LimitCandidate{x.ID, x.Username, LimitExpired})
			}
			if x.Traffic {
				out = append(out, LimitCandidate{x.ID, x.Username, LimitTraffic})
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read subscriber limits: %w", err)
	}
	return out, nil
}

// ApplyLimitCandidate rereads the predicate after the same lock used by
// ResetTraffic. Only the transaction that changes status enqueues its effects.
func (w *UserWriter) ApplyLimitCandidate(ctx context.Context, c LimitCandidate, at time.Time) (bool, error) {
	if c.Reason != LimitExpired && c.Reason != LimitTraffic {
		return false, errors.New("unknown subscription limit")
	}
	changed := false
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := contract.LockMembership(ctx, tx, c.ID); err != nil {
			return fmt.Errorf("serialize subscriber limit: %w", err)
		}
		q := sqlcgen.New(tx)
		u, err := q.LockLimitUser(ctx, c.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read current subscriber limit: %w", err)
		}
		if u.Status != "active" {
			return nil
		}
		if c.Reason == LimitExpired {
			if u.ExpireAt == nil || !u.ExpireAt.Before(at) {
				return nil
			}
		} else {
			if u.TrafficLimitBytes == nil {
				return nil
			}
			used, e := q.LockLimitTraffic(ctx, c.ID)
			if errors.Is(e, pgx.ErrNoRows) {
				return nil
			}
			if e != nil {
				return fmt.Errorf("read subscriber traffic: %w", e)
			}
			if used < *u.TrafficLimitBytes {
				return nil
			}
		}
		count, err := q.ApplyLimitStatus(ctx, sqlcgen.ApplyLimitStatusParams{ID: c.ID, Status: string(c.Reason), At: w.clock.Now()})
		if err != nil {
			return fmt.Errorf("apply subscriber limit: %w", err)
		}
		if count != 1 {
			return nil
		}
		if w.effects == nil {
			return ErrUserUpdateEffectsMissing
		}
		// Scheduled transitions emit status-changed; user.updated is an operator edit.
		if err := w.effects.EnqueueUserUpdate(ctx, tx, UserUpdateEvent{UserID: c.ID, Username: u.Username, StatusChange: &UserStatusChange{From: u.Status, To: string(c.Reason)}, ReconcileMembership: true}); err != nil {
			return fmt.Errorf("queue subscriber limit effects: %w", err)
		}
		changed = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("commit subscriber limit: %w", err)
	}
	return changed, nil
}
