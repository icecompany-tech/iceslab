package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertest"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

type healthTestRun func(context.Context, uuid.UUID) error

func (f healthTestRun) RunNodeHealth(ctx context.Context, id uuid.UUID) error { return f(ctx, id) }

func parseNodeHealthTestDSN(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_node_health_test" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid node health fixture DSN")
	}
	return u, nil
}

func TestScheduledNodeHealthDSNGuard(t *testing.T) {
	valid, err := parseNodeHealthTestDSN("postgresql://fixture@127.0.0.1:55432/iceslab_node_health_test")
	if err != nil || valid == nil {
		t.Fatal("valid loopback DSN rejected")
	}
	for _, raw := range []string{
		"postgres://fixture@localhost:55432/iceslab_node_health_test",
		"postgres://fixture@127.0.0.1/iceslab_node_health_test",
		"postgres://fixture@127.0.0.1:55432/other",
		"postgres://fixture@127.0.0.1:55432/iceslab_node_health_test?sslmode=disable",
		"postgres://fixture@[::1]:55432/iceslab_node_health_test",
		"http://fixture@127.0.0.1:55432/iceslab_node_health_test",
	} {
		if _, err := parseNodeHealthTestDSN(raw); err == nil {
			t.Fatalf("unsafe DSN accepted: %q", raw)
		}
	}
}

func TestScheduledNodeHealthValidation(t *testing.T) {
	if err := enqueueScheduledNodeHealth(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := enqueueScheduledNodeHealth(t.Context(), []uuid.UUID{uuid.New()}); err == nil {
		t.Fatal("missing River context accepted")
	}
	calls := 0
	w := nodeHealthWorker{runtime: healthTestRun(func(context.Context, uuid.UUID) error { calls++; return errors.New("synthetic read failure") })}
	if err := w.Work(t.Context(), &river.Job[scheduledNodeHealth]{}); err == nil || calls != 0 {
		t.Fatalf("invalid job ran: %v", err)
	}
	if err := w.Work(t.Context(), &river.Job[scheduledNodeHealth]{Args: scheduledNodeHealth{NodeID: uuid.New()}}); err == nil || calls != 1 {
		t.Fatalf("read failure lost: %v", err)
	}
}

func TestScheduledNodeHealthRiver(t *testing.T) {
	dsn := os.Getenv("ICESLAB_NODE_HEALTH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated iceslab_node_health_test PostgreSQL database")
	}
	_, err := parseNodeHealthTestDSN(dsn)
	if err != nil {
		t.Fatal("expected isolated iceslab_node_health_test on IPv4 loopback")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	pre, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var database string
	if err := pre.QueryRow(ctx, "SELECT current_database()").Scan(&database); err != nil || database != "iceslab_node_health_test" {
		pre.Close()
		t.Fatal("unexpected fixture database")
	}
	pre.Close()
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "..", "panel-backend", "prisma", "migrations")), logger); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var queued int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel_scheduler.river_job").Scan(&queued); err != nil || queued != 0 {
		t.Fatal("node health fixture queue is not empty")
	}
	const size = 81
	ids := make([]uuid.UUID, size)
	labels := make([]string, size)
	for i := range ids {
		ids[i] = uuid.New()
		labels[i] = ids[i].String()
	}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := pool.Exec(clean, "DELETE FROM panel_scheduler.river_job WHERE args->>'nodeId'=ANY($1::text[])", labels); err != nil {
			t.Error("node health cleanup failed")
			return
		}
		var left int
		if err := pool.QueryRow(clean, "SELECT count(*) FROM panel_scheduler.river_job WHERE args->>'nodeId'=ANY($1::text[])", labels).Scan(&left); err != nil || left != 0 {
			t.Error("node health fixture left River rows")
		}
	}()
	// All rows in this test run have private random IDs. The parent and both
	// independent consumers use the same queue and the production worker contract.
	producer, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: schema.StandSchedulerSchema, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	parent, stopParent := context.WithCancel(rivertest.WorkContext(ctx, producer))
	if err := enqueueScheduledNodeHealth(parent, append(append([]uuid.UUID{}, ids...), ids[0])); err != nil {
		t.Fatal(err)
	}
	stopParent()
	insertCtx := rivertest.WorkContext(ctx, producer)
	newClient := func(run healthTestRun, timeout time.Duration) *river.Client[pgx.Tx] {
		t.Helper()
		workers := river.NewWorkers()
		addScheduledNodeHealthWorker(workers, run)
		client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: schema.StandSchedulerSchema, Logger: logger, Workers: workers, Queues: map[string]river.QueueConfig{scheduledNodeHealthQueue: {MaxWorkers: scheduledNodeHealthConcurrency}}, JobTimeout: timeout})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	stop := func(client *river.Client[pgx.Tx]) {
		t.Helper()
		stopCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		if err := client.StopAndCancel(stopCtx); err != nil {
			t.Error(err)
		}
	}
	var active, peak, expired, started atomic.Int32
	latch := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(latch) }) }
	full := make(chan struct{}, 1)

	mine := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		mine[id] = true
	}
	first := newClient(func(ctx context.Context, id uuid.UUID) error {
		if !mine[id] {
			return nil
		}
		if started.Add(1) > scheduledNodeHealthConcurrency {
			<-latch
		}
		count := active.Add(1)
		defer active.Add(-1)
		for {
			old := peak.Load()
			if count <= old || peak.CompareAndSwap(old, count) {
				break
			}
		}
		if count == scheduledNodeHealthConcurrency {
			select {
			case full <- struct{}{}:
			default:
			}
		}
		<-ctx.Done()
		expired.Add(1)
		return fmt.Errorf("synthetic slow node: %w", ctx.Err())
	}, 300*time.Millisecond)
	firstCtx, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	if err := first.Start(firstCtx); err != nil {
		t.Fatal(err)
	}
	firstStopped := false
	defer func() {
		if !firstStopped {
			cancelFirst()
			release()
			stop(first)
		}
	}()
	select {
	case <-full:
	case <-ctx.Done():
		t.Fatal("eight slow nodes never started")
	}
	if err := enqueueScheduledNodeHealth(insertCtx, ids); err != nil {
		t.Fatal(err)
	}
	var count, distinct int
	if err := pool.QueryRow(ctx, `SELECT count(*),count(DISTINCT args->>'nodeId') FROM panel_scheduler.river_job WHERE kind='scheduled_node_health' AND args->>'nodeId'=ANY($1::text[])`, labels).Scan(&count, &distinct); err != nil || count != size || distinct != size {
		t.Fatalf("coalescing lost nodes or duplicated jobs %d/%d: %v", count, distinct, err)
	}

	wait := func(ok func() bool) {
		t.Helper()
		for !ok() {
			select {
			case <-ctx.Done():
				t.Fatal("timed out waiting for health workers")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait(func() bool {
		return expired.Load() >= scheduledNodeHealthConcurrency
	})
	cancelFirst()
	release()
	stop(first)
	firstStopped = true
	var attempted, untouched int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE attempt>0),count(*) FILTER(WHERE attempt=0) FROM panel_scheduler.river_job WHERE kind='scheduled_node_health' AND args->>'nodeId'=ANY($1::text[])`, labels).Scan(&attempted, &untouched); err != nil || attempted < scheduledNodeHealthConcurrency || untouched < 1 || attempted+untouched != size {
		t.Fatalf("lost durable progress: attempted=%d unstarted=%d err=%v", attempted, untouched, err)
	}
	if peak.Load() != scheduledNodeHealthConcurrency {
		t.Fatalf("unexpected concurrency %d", peak.Load())
	}
	// No new periodic scan or parent is run. A fresh consumer reads the durable
	// remainder and retries the timed-out observations.
	last := make(chan struct{}, 1)
	second := newClient(func(ctx context.Context, id uuid.UUID) error {
		if id == ids[size-1] {
			select {
			case last <- struct{}{}:
			default:
			}
			return nil
		}
		select {
		case <-time.After(12 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return fmt.Errorf("restart interrupted: %w", ctx.Err())
		}
	}, time.Second)
	if err := second.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer stop(second)
	select {
	case <-last:
	case <-ctx.Done():
		t.Fatal("last node never polled")
	}
	wait(func() bool {
		var completed int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel_scheduler.river_job WHERE kind='scheduled_node_health' AND args->>'nodeId'=ANY($1::text[]) AND state='completed'`, labels).Scan(&completed); err != nil {
			t.Fatal(err)
		}
		return completed == size
	})
	if err := enqueueScheduledNodeHealth(insertCtx, ids[size-1:]); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel_scheduler.river_job WHERE kind='scheduled_node_health' AND args->>'nodeId'=$1`, labels[size-1]).Scan(&count); err != nil || count != 2 {
		t.Fatalf("completed observation blocked the next poll %d: %v", count, err)
	}
	wait(func() bool {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel_scheduler.river_job WHERE kind='scheduled_node_health' AND args->>'nodeId'=$1 AND state='completed'`, labels[size-1]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 2
	})
}
