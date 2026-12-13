package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

type retentionOnlyRuntime struct{ runtime *standScheduleRuntime }

func (r retentionOnlyRuntime) Run(ctx context.Context, name string, slot time.Time) error {
	if name != "prune-node-minute-traffic" {
		return fmt.Errorf("unexpected retention operation %q", name)
	}
	return r.runtime.runRetention(ctx, name, slot)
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
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "..", "panel-backend", "prisma", "migrations")), logger); err != nil {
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
		   AND NOT EXISTS (SELECT 1 FROM panel_scheduler.river_job)`).Scan(&empty); err != nil || !empty {
		t.Fatal("retention fixture is not empty")
	}

	node := uuid.New()
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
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

	workers := river.NewWorkers()
	runtime := retentionOnlyRuntime{runtime: &standScheduleRuntime{pool: db, logger: logger}}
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
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if jobID != 0 {
			if _, err := db.Exec(cleanupCtx, "DELETE FROM panel_scheduler.river_job WHERE id=$1", jobID); err != nil {
				t.Errorf("cleanup retention River job: %v", err)
			}
		}
	}()
	job, err := client.Insert(ctx, scheduledOperation{Name: "prune-node-minute-traffic", ScheduledAt: slot}, &river.InsertOpts{Queue: scheduleQueue})
	if err != nil {
		t.Fatal("enqueue retention operation")
	}
	jobID = job.Job.ID
	deadline := time.Now().Add(12 * time.Second)
	for {
		var state string
		if err := db.QueryRow(ctx, "SELECT state::text FROM panel_scheduler.river_job WHERE id=$1", job.Job.ID).Scan(&state); err != nil {
			t.Fatal("read retention River state")
		}
		if state == "completed" {
			break
		}
		if state == "discarded" || state == "cancelled" || time.Now().After(deadline) {
			t.Fatalf("retention River job ended in state %s", state)
		}
		time.Sleep(25 * time.Millisecond)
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
