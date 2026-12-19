package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

type retentionOnlyRuntime struct {
	runtime *standScheduleRuntime
	allowed string
}

func (r retentionOnlyRuntime) Run(ctx context.Context, name string, slot time.Time) error {
	if name != r.allowed {
		return fmt.Errorf("unexpected retention operation %q", name)
	}
	return r.runtime.runRetention(ctx, name, slot)
}

func runRetentionRiverJob(t *testing.T, db *pgxpool.Pool, logger *slog.Logger, name string, slot time.Time) {
	t.Helper()
	workers := river.NewWorkers()
	runtime := retentionOnlyRuntime{runtime: &standScheduleRuntime{pool: db, logger: logger}, allowed: name}
	river.AddWorker(workers, &scheduleWorker{runtime: runtime})
	client, err := river.NewClient(riverpgxv5.New(db), &river.Config{
		Schema:  schema.StandSchedulerSchema,
		Logger:  logger,
		Workers: workers,
		Queues:  map[string]river.QueueConfig{scheduleQueue: {MaxWorkers: 1}},
	})
	if err != nil {
		t.Fatal("create retention River client")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatal("start retention River client")
	}
	var jobID int64
	defer func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := client.StopAndCancel(stopCtx); err != nil {
			t.Errorf("stop retention River client: %v", err)
		}
		cleanupCtx, cleanup := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanup()
		if jobID != 0 {
			if _, err := db.Exec(cleanupCtx, "DELETE FROM panel_scheduler.river_job WHERE id=$1", jobID); err != nil {
				t.Errorf("cleanup retention River job: %v", err)
			}
		}
	}()
	job, err := client.Insert(ctx, scheduledOperation{Name: name, ScheduledAt: slot}, &river.InsertOpts{Queue: scheduleQueue})
	if err != nil {
		t.Fatal("enqueue retention operation")
	}
	jobID = job.Job.ID
	deadline := time.Now().Add(100 * time.Second)
	for {
		var state string
		var attempt int
		if err := db.QueryRow(ctx, "SELECT state::text,attempt FROM panel_scheduler.river_job WHERE id=$1", jobID).Scan(&state, &attempt); err != nil {
			t.Fatal("read retention River state")
		}
		if attempt > 1 || state == "retryable" {
			t.Fatalf("unexpected River retry state=%s attempt=%d", state, attempt)
		}
		if state == "completed" {
			return
		}
		if state == "discarded" || state == "cancelled" || time.Now().After(deadline) {
			t.Fatalf("retention River job ended in state %s", state)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestRetentionRiverMinute(t *testing.T) {
	dsn := os.Getenv("ICESLAB_RETENTION_RIVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated iceslab_retention_river_test PostgreSQL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Port() == "" || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_retention_river_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected isolated iceslab_retention_river_test on IPv4 loopback")
	}
	dsn += "?sslmode=disable"
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "iceslab_retention_river_test" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a direct loopback PostgreSQL connection")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "db", "migrations")), logger); err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open retention fixture")
	}
	defer db.Close()
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire retention fixture guard")
	}
	defer guard.Release()
	var locked bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.retention.river.fixture',0))").Scan(&locked); err != nil || !locked {
		t.Fatal("could not reserve retention fixture")
	}
	defer func() {
		_, _ = guard.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtextextended('iceslab.retention.river.fixture',0))")
	}()
	var empty bool
	if err := guard.QueryRow(ctx, `
		SELECT current_database()='iceslab_retention_river_test'
		   AND NOT EXISTS (SELECT 1 FROM nodes)
		   AND NOT EXISTS (SELECT 1 FROM node_minute_traffic)
 AND NOT EXISTS (SELECT 1 FROM panel.node_counter_snapshots)
		   AND NOT EXISTS (SELECT 1 FROM panel_scheduler.river_job)`).Scan(&empty); err != nil || !empty {
		t.Fatal("retention fixture is not empty")
	}

	node, orphan, receipt := uuid.New(), uuid.New(), uuid.New()
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Exec(cleanupCtx, "DELETE FROM panel.node_counter_snapshots WHERE node_id IN ($1,$2)", node, orphan); err != nil {
			t.Errorf("cleanup counters: %v", err)
		}
		if _, err := db.Exec(cleanupCtx, "DELETE FROM node_minute_traffic WHERE node_id=$1", node); err != nil {
			t.Errorf("cleanup retention rows: %v", err)
		}
		if _, err := db.Exec(cleanupCtx, "DELETE FROM nodes WHERE id=$1", node); err != nil {
			t.Errorf("cleanup retention node: %v", err)
		}

	}()
	slot := time.Date(2026, 12, 13, 12, 5, 0, 0, time.UTC)
	cutoff := slot.Truncate(time.Millisecond).Add(-24 * time.Hour)
	oldAt, equalAt, newAt := cutoff.Add(-time.Microsecond), cutoff, cutoff.Add(time.Microsecond)
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,$3,'online','fixture',now())`, node, "retention-river-"+node.String()[:8], "127.0.0.1:1"); err != nil {
		t.Fatal("insert retention node")
	}
	if _, err := db.Exec(ctx, `INSERT INTO node_minute_traffic(node_id,minute,bytes) VALUES($1,$2,11),($1,$3,22),($1,$4,33)`, node, oldAt, equalAt, newAt); err != nil {
		t.Fatal("insert retention rows")
	}

	if _, err := db.Exec(ctx, "INSERT INTO node_stats_poll_cursors(node_id,observation_id) VALUES ($1,$2)", node, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO panel.node_counter_snapshots(node_id,observation_id,counters) VALUES ($1,$3,'{"total":[2,3]}'),($2,$3,'{"total":[7,9]}')`, node, orphan, receipt); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		runRetentionRiverJob(t, db, logger, "prune-node-minute-traffic", slot)
		var valid bool
		if err := db.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(node_id=$1 AND observation_id=$2 AND counters='{"total":[2,3]}'::jsonb) FROM panel.node_counter_snapshots`, node, receipt).Scan(&valid); err != nil || !valid {
			t.Fatalf("counter retention valid=%v err=%v", valid, err)
		}
	}
	var old, equal, newer int
	if err := db.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE minute=$2), count(*) FILTER (WHERE minute=$3), count(*) FILTER (WHERE minute=$4)
		FROM node_minute_traffic WHERE node_id=$1`, node, oldAt, equalAt, newAt).Scan(&old, &equal, &newer); err != nil {
		t.Fatal("read retention rows")
	}
	if old != 0 || equal != 1 || newer != 1 {
		t.Fatalf("retention result old/equal/new=%d/%d/%d, want 0/1/1", old, equal, newer)
	}
}

// Observe the command tag of the production DELETE, including a zero-row retry.
type requestPruneTrace struct {
	calls atomic.Int64
	rows  atomic.Int64
}
type requestPruneKey struct{}

func (p *requestPruneTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(q.SQL, "-- name: PruneSubscriptionRequests ") {
		return context.WithValue(ctx, requestPruneKey{}, true)
	}
	return ctx
}

func (p *requestPruneTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryEndData) {
	if ctx.Value(requestPruneKey{}) == true && q.Err == nil && q.CommandTag.Delete() {
		p.rows.Add(q.CommandTag.RowsAffected())
		p.calls.Add(1)
	}
}

func seedRequestRetention(t *testing.T, ctx context.Context, db *pgxpool.Pool, slot time.Time, rows int64) func() {
	t.Helper()
	user := uuid.New()
	_, err := db.Exec(ctx, `INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
 VALUES($1,'retention','retention','fixture','fixture','fixture','fixture','fixture',$1,now())`, user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := db.Exec(cleanup, "DELETE FROM users WHERE id=$1", user); err != nil {
			t.Error(err)
		}
	})
	cutoff := slot.Add(-90 * 24 * time.Hour)
	for start := int64(0); start < rows; start += 50000 {
		_, err = db.Exec(ctx, `INSERT INTO subscription_request_history(user_id,request_ip,user_agent,requested_at)
 SELECT $1,'10.0.0.1','Happ/3.8.1',date_trunc('day',$2::timestamptz,'UTC') - interval '24 hours' + (i::float8/$3::bigint)*interval '24 hours'
 FROM generate_series($4::bigint,$5::bigint) i`, user, cutoff, rows, start, min(start+49999, rows-1))
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(ctx, `INSERT INTO subscription_request_history(user_id,requested_at) VALUES($1,$2::timestamptz),($1,$2::timestamptz+interval '1 microsecond')`, user, cutoff); err != nil {
		t.Fatal(err)
	}
	check := func(expected int64) {
		t.Helper()
		var ok bool
		err := db.QueryRow(ctx, `SELECT count(*)=$3::bigint+2 AND bool_and(user_id=$1)
 AND count(*) FILTER (WHERE requested_at >= date_trunc('day',$2::timestamptz,'UTC')-interval '24 hours' AND requested_at < date_trunc('day',$2::timestamptz,'UTC'))=$3
 AND count(*) FILTER (WHERE requested_at=$2)=1
 AND count(*) FILTER (WHERE requested_at=$2+interval '1 microsecond')=1
 FROM subscription_request_history`, user, cutoff, expected).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("unexpected subscription history, expected old=%d equal=1 newer=1 err=%v", expected, err)
		}
	}
	check(rows)
	return func() { check(0) }
}

func TestRetentionRiverHistory(t *testing.T) {
	dsn := os.Getenv("ICESLAB_RETENTION_HISTORY_RIVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated iceslab_retention_history_river_test PostgreSQL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Port() == "" || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_retention_history_river_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected isolated iceslab_retention_history_river_test on IPv4 loopback")
	}
	dsn += "?sslmode=disable"
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "iceslab_retention_history_river_test" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a direct loopback PostgreSQL connection")
	}
	rows := int64(1)
	timeout := 45 * time.Second
	if os.Getenv("ICESLAB_RETENTION_LARGE") == "1" {
		rows = 7600000
		timeout = 20 * time.Minute
	}
	trace := &requestPruneTrace{}
	cfg.ConnConfig.Tracer = trace
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "db", "migrations")), logger); err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open retention history fixture")
	}
	t.Cleanup(db.Close)
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire retention history fixture guard")
	}
	t.Cleanup(guard.Release)
	var locked bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.retention.history.river.fixture',0))").Scan(&locked); err != nil || !locked {
		t.Fatal("could not reserve retention history fixture")
	}
	t.Cleanup(func() {
		_, _ = guard.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtextextended('iceslab.retention.history.river.fixture',0))")
	})
	var empty bool
	if err := guard.QueryRow(ctx, `
		SELECT current_database()='iceslab_retention_history_river_test'
		   AND NOT EXISTS (SELECT 1 FROM node_user_usage_history)
		   AND NOT EXISTS (SELECT 1 FROM node_usage_history)
		   AND NOT EXISTS (SELECT 1 FROM subscription_request_history)
		   AND NOT EXISTS (SELECT 1 FROM subscription_events)
		   AND NOT EXISTS (SELECT 1 FROM node_bootstrap_tokens)
		   AND NOT EXISTS (SELECT 1 FROM hwid_user_devices)
		   AND NOT EXISTS (SELECT 1 FROM admin_audit_events)
		   AND NOT EXISTS (SELECT 1 FROM users)
		   AND NOT EXISTS (SELECT 1 FROM node_user_traffic_snapshot)
		   AND NOT EXISTS (SELECT 1 FROM erased_user_sources)
		   AND NOT EXISTS (SELECT 1 FROM panel_scheduler.river_job)`).Scan(&empty); err != nil || !empty {
		t.Fatal("retention history fixture is not empty")
	}

	slot := time.Date(2026, 12, 13, 3, 30, 0, 0, time.UTC)
	cutoff := slot.Truncate(time.Millisecond).Add(-365 * 24 * time.Hour)
	oldAt, equalAt, newAt := cutoff.Add(-time.Microsecond), cutoff, cutoff.Add(time.Microsecond)
	ids := make([]int64, 3)
	defer func() {
		cleanupCtx, cleanup := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanup()
		if _, err := db.Exec(cleanupCtx, "DELETE FROM admin_audit_events WHERE id=ANY($1::bigint[])", ids); err != nil {
			t.Errorf("cleanup retention history rows: %v", err)
		}
	}()

	for i, at := range []time.Time{oldAt, equalAt, newAt} {
		if err := db.QueryRow(ctx, `
			INSERT INTO admin_audit_events(at,actor_kind,actor_label,action,target_kind,target_label,outcome,detail)
			VALUES($1,'system','retention-history-fixture','retention.fixture','fixture',$2,'ok','{}'::jsonb)
			RETURNING id`, at, fmt.Sprintf("retention-%d", i)).Scan(&ids[i]); err != nil {
			t.Fatal("insert retention history row")
		}
	}
	check := seedRequestRetention(t, ctx, db, slot, rows)
	for pass := int64(1); pass <= 2; pass++ {
		start := time.Now()
		runRetentionRiverJob(t, db, logger, "prune-history", slot)
		t.Logf("pass=%d total deleted=%d elapsed=%v", pass, trace.rows.Load(), time.Since(start))
		if trace.calls.Load() != pass || trace.rows.Load() != rows {
			t.Fatalf("unexpected deletes calls=%d rows=%d", trace.calls.Load(), trace.rows.Load())
		}
		check()
	}
	var old, equal, newer int
	if err := db.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE id=$1), count(*) FILTER (WHERE id=$2), count(*) FILTER (WHERE id=$3)
		FROM admin_audit_events`, ids[0], ids[1], ids[2]).Scan(&old, &equal, &newer); err != nil {
		t.Fatal("read retention history rows")
	}
	if old != 0 || equal != 1 || newer != 1 {
		t.Fatalf("retention history result old/equal/new=%d/%d/%d, want 0/1/1", old, equal, newer)
	}
}
