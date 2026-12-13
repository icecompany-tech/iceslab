package app

import (
	"context"
	"errors"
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
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
)

func parseOrphanRiverTestDSN(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_orphan_river_test" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid orphan River fixture DSN")
	}
	return u, nil
}

func TestOrphanRiverDSNGuard(t *testing.T) {
	if u, err := parseOrphanRiverTestDSN("postgresql://fixture@127.0.0.1:55432/iceslab_orphan_river_test"); err != nil || u == nil {
		t.Fatal("valid loopback orphan River DSN rejected")
	}
	for _, raw := range []string{
		"postgres://fixture@localhost:55432/iceslab_orphan_river_test",
		"postgres://fixture@127.0.0.1/iceslab_orphan_river_test",
		"postgres://fixture@127.0.0.1:55432/other",
		"postgres://fixture@127.0.0.1:55432/iceslab_orphan_river_test?sslmode=disable",
		"postgres://fixture@[::1]:55432/iceslab_orphan_river_test",
		"http://fixture@127.0.0.1:55432/iceslab_orphan_river_test",
	} {
		if _, err := parseOrphanRiverTestDSN(raw); err == nil {
			t.Fatalf("unsafe orphan River DSN accepted: %q", raw)
		}
	}
}

func TestOrphanRiverSchedule(t *testing.T) {
	dsn := os.Getenv("ICESLAB_ORPHAN_RIVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a dedicated iceslab_orphan_river_test PostgreSQL database")
	}
	if _, err := parseOrphanRiverTestDSN(dsn); err != nil {
		t.Fatal("expected isolated orphan River database on IPv4 loopback")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	pre, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var database string
	if err := pre.QueryRow(ctx, "SELECT current_database()").Scan(&database); err != nil || database != "iceslab_orphan_river_test" {
		pre.Close()
		t.Fatal("unexpected orphan River fixture database")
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
	var queued, membershipQueued, schedulerQueued, nodes, users, receipts int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE queue='memberships'), count(*) FILTER (WHERE queue='scheduler')
		FROM panel.river_job`).Scan(&queued, &membershipQueued, &schedulerQueued); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM nodes").Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel.orphan_reconcile_receipts").Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if queued != 0 || membershipQueued != 0 || schedulerQueued != 0 || nodes != 0 || users != 0 || receipts != 0 {
		t.Fatal("orphan River fixture is not empty")
	}

	userID := uuid.New()
	shortID := userID.String()[:8]
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `INSERT INTO users(
		id,short_id,username,status,subscription_token,hysteria_password,
		amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,
		created_at,updated_at)
		VALUES($1,$2,$3,'disabled',$4,'fixture','fixture','fixture','fixture',$5,$6,$7)`,
		userID, shortID, "orphan-river-"+shortID, userID.String(), uuid.New(), now.Add(-2*time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	day := now.Unix() / 86400
	var scheduleIDs []int64
	cleanup := func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if len(scheduleIDs) > 0 {
			if _, err := pool.Exec(clean, "DELETE FROM panel_scheduler.river_job WHERE id=ANY($1::bigint[])", scheduleIDs); err != nil {
				t.Error("orphan scheduler job cleanup failed")
			}
		}
		if _, err := pool.Exec(clean, "DELETE FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=$1::text", userID.String()); err != nil {
			t.Error("orphan River job cleanup failed")
		}
		if _, err := pool.Exec(clean, "DELETE FROM panel.river_job WHERE kind='membership_entry_roster_sweep'"); err != nil {
			t.Error("orphan roster sweep cleanup failed")
		}
		if _, err := pool.Exec(clean, "DELETE FROM panel.orphan_reconcile_receipts WHERE day_bucket=$1 AND subscriber_hash=sha256(uuid_send($2::uuid) || int8send($1::bigint))", day, userID); err != nil {
			t.Error("orphan receipt cleanup failed")
		}
		if _, err := pool.Exec(clean, "DELETE FROM users WHERE id=$1", userID); err != nil {
			t.Error("orphan user cleanup failed")
		}
		var leftJobs, leftSchedule, leftSweeps, leftReceipts, leftUsers int
		if len(scheduleIDs) > 0 {
			if err := pool.QueryRow(clean, "SELECT count(*) FROM panel_scheduler.river_job WHERE id=ANY($1::bigint[])", scheduleIDs).Scan(&leftSchedule); err != nil || leftSchedule != 0 {
				t.Error("orphan River fixture left a scheduler job")
			}
		}
		if err := pool.QueryRow(clean, "SELECT count(*) FROM panel.river_job WHERE kind='membership_entry_roster_sweep'").Scan(&leftSweeps); err != nil || leftSweeps != 0 {
			t.Error("orphan River fixture left a roster sweep")
		}
		if err := pool.QueryRow(clean, "SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=$1::text", userID.String()).Scan(&leftJobs); err != nil || leftJobs != 0 {
			t.Error("orphan River fixture left a membership job")
		}
		if err := pool.QueryRow(clean, "SELECT count(*) FROM panel.orphan_reconcile_receipts WHERE day_bucket=$1 AND subscriber_hash=sha256(uuid_send($2::uuid) || int8send($1::bigint))", day, userID).Scan(&leftReceipts); err != nil || leftReceipts != 0 {
			t.Error("orphan River fixture left a receipt")
		}
		if err := pool.QueryRow(clean, "SELECT count(*) FROM users WHERE id=$1", userID).Scan(&leftUsers); err != nil || leftUsers != 0 {
			t.Error("orphan River fixture left a user")
		}
	}
	defer cleanup()

	writers, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &standScheduleRuntime{writers: writers}
	workers := river.NewWorkers()
	river.AddWorker(workers, &scheduleWorker{runtime: runtime})
	scheduler, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Schema: schema.StandSchedulerSchema, Logger: logger, Workers: workers,
		Queues: map[string]river.QueueConfig{scheduleQueue: {MaxWorkers: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := scheduler.StopAndCancel(stopCtx); err != nil {
			t.Error("scheduler River worker did not stop")
		}
	}()
	slot := now.Truncate(10 * time.Minute)
	enqueueSchedule := func(at time.Time) int64 {
		t.Helper()
		job, err := scheduler.Insert(ctx, scheduledOperation{Name: "reconcile-orphan-users", ScheduledAt: at}, &river.InsertOpts{Queue: scheduleQueue, UniqueOpts: river.UniqueOpts{ByArgs: true}})
		if err != nil {
			t.Fatal(err)
		}
		scheduleIDs = append(scheduleIDs, job.Job.ID)
		return job.Job.ID
	}
	waitScheduled := func(id int64) {
		t.Helper()
		deadline := time.NewTimer(20 * time.Second)
		defer deadline.Stop()
		for {
			var state string
			if err := pool.QueryRow(ctx, "SELECT state FROM panel_scheduler.river_job WHERE id=$1", id).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state == "completed" {
				return
			}
			if state == "discarded" || state == "cancelled" {
				t.Fatalf("orphan schedule River job ended in state %s", state)
			}
			select {
			case <-deadline.C:
				t.Fatal("orphan schedule River job did not complete")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	firstSchedule := enqueueSchedule(slot)
	waitScheduled(firstSchedule)
	var jobs, pending, receiptCount int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state NOT IN ('completed','discarded','cancelled'))
		FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=$1::text`, userID.String()).Scan(&jobs, &pending); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel.orphan_reconcile_receipts WHERE day_bucket=$1 AND subscriber_hash=sha256(uuid_send($2::uuid) || int8send($1::bigint))", day, userID).Scan(&receiptCount); err != nil {
		t.Fatal(err)
	}
	if jobs != 1 || pending != 1 || receiptCount != 1 {
		t.Fatalf("unexpected orphan schedule state jobs=%d pending=%d receipts=%d", jobs, pending, receiptCount)
	}

	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan error, 1)
	go func() { workerDone <- membership.Run(workerCtx, pool, logger) }()
	defer func() {
		stopWorker()
		select {
		case err := <-workerDone:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Error("membership River worker failed")
			}
		case <-time.After(15 * time.Second):
			t.Error("membership River worker did not stop")
		}
	}()
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	for {
		var state string
		if err := pool.QueryRow(ctx, "SELECT state FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=$1::text", userID.String()).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "completed" {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("orphan River job did not complete")
		case <-time.After(20 * time.Millisecond):
		}
	}
	secondSchedule := enqueueSchedule(slot.Add(10 * time.Minute))
	waitScheduled(secondSchedule)
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=$1::text`, userID.String()).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 1 {
		t.Fatalf("same-day orphan sweep enqueued duplicate job: %d", jobs)
	}
}
