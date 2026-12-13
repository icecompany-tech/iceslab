package app

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

// Old rows can outlive a schedule change. Wait for each terminal state before
// inserting its successor so an earlier success cannot conceal a stuck queue.
func TestStandSchedulerLegacySlots(t *testing.T) {
	dsn := os.Getenv("ICESLAB_SCHEDULE_SLOTS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated iceslab_schedule_slots_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_schedule_slots_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("dedicated loopback database required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := pgxpool.ParseConfig(dsn + "?sslmode=disable")
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("unexpected database configuration")
	}
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open isolated database")
	}
	defer db.Close()
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire guard")
	}
	defer guard.Release()
	var allowed bool
	if err := guard.QueryRow(ctx, `SELECT current_database()='iceslab_schedule_slots_test' AND pg_try_advisory_lock(759801687)`).Scan(&allowed); err != nil || !allowed {
		t.Fatal("scheduler fixture busy or wrong database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../panel-backend/prisma/migrations"), logger); err != nil {
		t.Fatal("bootstrap scheduler fixture")
	}
	const jobs = schema.StandSchedulerSchema + ".river_job"
	if err := db.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM "+jobs+")").Scan(&allowed); err != nil || !allowed {
		t.Fatal("expected empty scheduler queue")
	}
	runtime := &scheduleTestRuntime{calls: make(chan scheduledOperation, 8)}
	workers := river.NewWorkers()
	river.AddWorker(workers, &scheduleWorker{runtime: runtime})
	client, err := river.NewClient(riverpgxv5.New(db), &river.Config{Schema: schema.StandSchedulerSchema, Logger: logger, Workers: workers, Queues: map[string]river.QueueConfig{scheduleQueue: {MaxWorkers: 1}}})
	if err != nil {
		t.Fatal("create scheduler client")
	}
	if err = client.Start(ctx); err != nil {
		t.Fatal("start scheduler client")
	}
	var ids []int64
	defer func() {
		stop, release := context.WithTimeout(context.Background(), 10*time.Second)
		defer release()
		if err := client.StopAndCancel(stop); err != nil {
			t.Error("stop scheduler client")
		}
		if _, err := db.Exec(stop, "DELETE FROM "+jobs+" WHERE id=ANY($1::bigint[])", ids); err != nil {
			t.Error("clean scheduler rows")
		}
	}()
	for _, tc := range []struct {
		name         string
		hour, minute int
		want         string
	}{
		{"node-cert-renew", 4, 0, "cancelled"}, {"node-cert-renew", 4, 20, "completed"},
		{"node-drawing-check", 10, 10, "cancelled"}, {"node-drawing-check", 10, 40, "completed"},
	} {
		slot := time.Date(2026, 12, 13, tc.hour, tc.minute, 0, 0, time.UTC)
		job, err := client.Insert(ctx, scheduledOperation{Name: tc.name, ScheduledAt: slot}, &river.InsertOpts{Queue: scheduleQueue})
		if err != nil {
			t.Fatal("enqueue scheduler slot")
		}
		ids = append(ids, job.Job.ID)
		for {
			var state string
			var attempt int
			if err := db.QueryRow(ctx, "SELECT state::text,attempt FROM "+jobs+" WHERE id=$1", job.Job.ID).Scan(&state, &attempt); err != nil {
				t.Fatal("read scheduler slot")
			}
			if state == tc.want && attempt == 1 {
				break
			}
			if state != "available" && state != "running" {
				t.Fatalf("%s %s state=%s attempt=%d", tc.name, slot, state, attempt)
			}
			select {
			case <-ctx.Done():
				t.Fatal("scheduler timeout")
			case <-time.After(40 * time.Millisecond):
			}
		}
		if tc.want == "completed" {
			select {
			case got := <-runtime.calls:
				if got.Name != tc.name || !got.ScheduledAt.Equal(slot) {
					t.Fatal("wrong operation dispatched")
				}
			default:
				t.Fatal("current slot missing")
			}
		}
		if len(runtime.calls) != 0 {
			t.Fatal("unexpected runtime dispatch")
		}
	}
}
