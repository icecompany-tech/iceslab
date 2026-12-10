// Package resetwindow applies one UTC scheduled traffic reset to subscriber rows.
package resetwindow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/resetwindow/sqlcgen"
	"github.com/jackc/pgx/v5"
)

const batchSize = 64

type database interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}
type Effect func(context.Context, pgx.Tx, uuid.UUID, string, int64, bool) error

// Valid checks the calendar carried by the original BullMQ registration.
func Valid(strategy string, slot time.Time) bool {
	t := slot.UTC()
	if t.IsZero() || t.Hour() != 0 || t.Second() != 0 || t.Nanosecond() != 0 {
		return false
	}
	switch strategy {
	case "day":
		return t.Minute() == 5
	case "week":
		return t.Weekday() == time.Monday && t.Minute() == 15
	case "month":
		return t.Day() == 1 && t.Minute() == 20
	case "rolling":
		return t.Minute() == 10
	default:
		return false
	}
}

// Run advances the cursor in the same transaction as the usage, status and
// notification writes. Concurrent calls for a strategy serialize only one
// bounded page at a time; newer runs finish an interrupted window first.
func Run(ctx context.Context, db database, clock kernel.Clock, strategy string, slot time.Time, effect Effect) (int, error) {
	slot = slot.UTC()
	if !Valid(strategy, slot) {
		return 0, errors.New("invalid traffic reset schedule")
	}
	total := 0
	for {
		var done bool
		var count int
		err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var err error
			count, done, err = batch(ctx, tx, clock, strategy, slot, effect)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("commit scheduled traffic reset: %w", err)
		}
		total += count
		if done {
			return total, nil
		}
	}
}

func batch(ctx context.Context, tx pgx.Tx, clock kernel.Clock, strategy string, requested time.Time, effect Effect) (int, bool, error) {
	q := sqlcgen.New(tx)
	inserted, err := q.BeginWindow(ctx, sqlcgen.BeginWindowParams{Strategy: strategy, Slot: requested})
	if err != nil {
		return 0, false, fmt.Errorf("initialize reset window: %w", err)
	}
	if inserted != 0 {
		return 0, false, nil
	} // Commit the pending window even if its first page later fails.
	win, err := q.ReadWindow(ctx, strategy)
	if err != nil {
		return 0, false, fmt.Errorf("lock reset window: %w", err)
	}
	if win.Slot.After(requested) || win.Slot.Equal(requested) && win.Completed {
		return 0, true, nil
	}
	if win.Completed {
		if err := q.SaveWindow(ctx, sqlcgen.SaveWindowParams{Strategy: strategy, Slot: requested}); err != nil {
			return 0, false, fmt.Errorf("begin next reset window: %w", err)
		}
		return 0, false, nil
	}
	ids, err := q.Candidates(ctx, sqlcgen.CandidatesParams{Strategy: strategy, Slot: win.Slot, AfterID: win.LastUserID, PageSize: batchSize})
	if err != nil {
		return 0, false, fmt.Errorf("read reset candidates: %w", err)
	}
	count := 0
	var cutoff *time.Time
	if strategy == "rolling" {
		at := win.Slot.Add(-30 * 24 * time.Hour)
		cutoff = &at
	}
	at := clock.Now().UTC().Truncate(time.Millisecond)
	for _, id := range ids {
		if err := contract.LockMembership(ctx, tx, id); err != nil {
			return 0, false, fmt.Errorf("serialize scheduled reset: %w", err)
		}
		u, err := q.LockCandidate(ctx, sqlcgen.LockCandidateParams{ID: id, Strategy: strategy})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, false, fmt.Errorf("lock reset subscriber: %w", err)
		}
		used, eligible, err := metering.ResetScheduledUsage(ctx, tx, id, at, cutoff)
		if err != nil {
			return 0, false, fmt.Errorf("apply scheduled usage reset: %w", err)
		}
		if !eligible {
			continue
		}
		resumed := false
		if u.Status == "limited" {
			n, err := q.ResumeLimited(ctx, sqlcgen.ResumeLimitedParams{ID: id, At: at})
			if err != nil {
				return 0, false, fmt.Errorf("resume scheduled subscriber: %w", err)
			}
			resumed = n == 1
		}
		if err := effect(ctx, tx, id, u.Username, used, resumed); err != nil {
			return 0, false, fmt.Errorf("enqueue scheduled reset effects: %w", err)
		}
		count++
	}
	if len(ids) > 0 {
		win.LastUserID = &ids[len(ids)-1]
	}
	done := len(ids) < batchSize
	if err := q.SaveWindow(ctx, sqlcgen.SaveWindowParams{Strategy: strategy, Slot: win.Slot, LastID: win.LastUserID, Complete: done}); err != nil {
		return 0, false, fmt.Errorf("save reset window: %w", err)
	}
	if !win.Slot.Equal(requested) {
		return 0, false, nil
	}
	return count, done, nil
}
