package parity_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
)

// t273AssertPollWait proves that ImportUsage does not accept a migration while
// a collector is concurrently publishing local traffic for the same user.
// The collector holds FOR KEY SHARE until its counters and online marker are
// committed; the importer must be observed waiting before that commit.
func t273AssertPollWait(t *testing.T, f productAccessOperator, user uuid.UUID, source string, limit *int64, baseline metering.MigrationUsage) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()

	poll, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal("begin synthetic poll")
	}
	importer, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		_ = poll.Rollback(context.Background())
		t.Fatal("begin competing import")
	}
	done := make(chan struct{})
	started := false
	var result t273PollImportResult
	defer func() {
		cancel()
		_ = poll.Rollback(context.Background())
		if started {
			<-done
		}
		_ = importer.Rollback(context.Background())
	}()

	before := t273ReadUsage(t, poll, user)
	if !before.matches(baseline) {
		t.Fatal("synthetic poll started from the wrong usage snapshot")
	}
	var locked uuid.UUID
	if err := poll.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 FOR KEY SHARE`, user).Scan(&locked); err != nil || locked != user {
		t.Fatal("synthetic poll did not hold the subscriber key-share lock")
	}
	pollAfter := migrationUsageAdd(baseline, 13)
	pollAt := time.Date(2026, 12, 15, 9, 10, 11, 654000000, time.UTC)
	if _, err := poll.Exec(ctx, `UPDATE user_traffic
		SET used_traffic_bytes=$2,lifetime_traffic_bytes=$3,online_at=$4 WHERE user_id=$1`, user, pollAfter.UsedBytes, pollAfter.LifetimeBytes, pollAt); err != nil {
		t.Fatal("publish synthetic local poll")
	}
	pollState := t273ReadUsage(t, poll, user)
	if !pollState.matches(pollAfter) || pollState.online == nil || !pollState.online.Equal(pollAt) {
		t.Fatal("synthetic local poll did not establish its exact state")
	}

	holder := int64(poll.Conn().PgConn().PID())
	waiter := int64(importer.Conn().PgConn().PID())
	go func() {
		defer close(done)
		result.changed, result.err = metering.ImportUsage(ctx, importer, metering.UsageTransfer{
			UserID: user, SourceID: source, LimitBytes: limit, Strategy: "no_reset", Before: baseline, After: pollAfter,
		})
	}()
	started = true

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	blocked := false
	for ctx.Err() == nil && !blocked {
		if err := poll.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", holder, waiter).Scan(&blocked); err != nil {
			t.Fatal("observe migration lock wait")
		}
		if blocked {
			break
		}
		select {
		case <-done:
			t.Fatalf("import did not wait for poll: changed=%t err=%s", result.changed, t273ErrorState(result.err))
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
	if !blocked {
		t.Fatal("importer never waited on the poll transaction")
	}
	if err := poll.Commit(ctx); err != nil {
		t.Fatal("commit synthetic poll")
	}
	<-done
	observed := t273ReadUsage(t, importer, user)
	if !t273SameUsageState(pollState, observed) {
		t.Fatal("conflicting import changed the row before rollback")
	}
	if err := importer.Rollback(context.Background()); err != nil {
		t.Fatal("rollback conflicting import")
	}
	if result.changed || !errors.Is(result.err, metering.ErrUsageConflict) {
		t.Fatalf("local poll collision was accepted: changed=%t err=%s", result.changed, t273ErrorState(result.err))
	}
	if observed := t273ReadUsage(t, f.pool, user); !t273SameUsageState(pollState, observed) {
		t.Fatal("poll counters, online marker or xmin changed after conflict")
	}
}

type t273PollImportResult struct {
	changed bool
	err     error
}
