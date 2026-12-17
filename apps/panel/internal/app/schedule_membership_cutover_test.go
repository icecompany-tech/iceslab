package app

import (
	"context"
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

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

// A legacy removeUser job can remain in Redis after the disabled status commits.
// The fixture models the committed PG state after stopping BullMQ, with no Go
// membership job for either subscriber. It exercises the first Go orphan sweep.
func TestBullMQRiverCutoverOrphanSweepMissesAgedRevocation(t *testing.T) {
	const fixtureDB = "iceslab_membership_cutover_test"
	dsn := os.Getenv("ICESLAB_MEMBERSHIP_CUTOVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh iceslab_membership_cutover_test PostgreSQL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.EscapedPath() != "/"+fixtureDB || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected a dedicated membership cutover database on IPv4 loopback")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open membership cutover fixture")
	}
	defer pool.Close()
	var database string
	var initialized bool
	if err := pool.QueryRow(ctx, `SELECT current_database(), EXISTS (
		SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname IN ('public','panel','panel_scheduler')
	)`).Scan(&database, &initialized); err != nil || database != fixtureDB || initialized {
		t.Fatal("expected a fresh membership cutover fixture")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "db", "migrations")), logger); err != nil {
		t.Fatal(err)
	}

	slot := time.Now().UTC().Truncate(10 * time.Minute)
	sweepAt := slot.Add(time.Minute)
	cases := []struct {
		name    string
		id      uuid.UUID
		age     time.Duration
		wantJob int
	}{
		{name: "inside recovery window", id: uuid.New(), age: 24*time.Hour - time.Second, wantJob: 1},
		{name: "aged out before sweep", id: uuid.New(), age: 24*time.Hour + time.Second, wantJob: 0},
	}
	for _, c := range cases {
		updated := sweepAt.Add(-c.age)
		if _, err := pool.Exec(ctx, `INSERT INTO users(
			id,short_id,username,status,subscription_token,hysteria_password,
			amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,created_at,updated_at)
			VALUES($1,$2,$3,'disabled',$4,'fixture','fixture','fixture','fixture',$5,$6,$7)`,
			c.id, c.id.String()[:8], "cutover-"+c.id.String()[:8], c.id.String(), uuid.New(), updated.Add(-time.Hour), updated); err != nil {
			t.Fatal(err)
		}
	}

	writers, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	effects := userUpdateEffects{nodes: writers.nodes, notifications: writers.notifications, logger: logger}
	writers.UserWriter = users.NewUserWriter(pool, effects, kernel.FixedClock(sweepAt))
	scheduler, err := scheduleClient(pool, logger, &standScheduleRuntime{writers: writers})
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
			t.Error(err)
		}
	}()
	job, err := scheduler.Insert(ctx, scheduledOperation{Name: "reconcile-orphan-users", ScheduledAt: slot}, &river.InsertOpts{Queue: scheduleQueue})
	if err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		row, err := scheduler.JobGet(ctx, job.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.Attempt > 1 || len(row.Errors) != 0 || row.State == "discarded" || row.State == "cancelled" {
			t.Fatalf("orphan sweep did not succeed on its first attempt (state %s)", row.State)
		}
		if row.State == "completed" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("orphan sweep did not complete")
		case <-ticker.C:
		}
	}

	day := sweepAt.Unix() / 86400
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var pending, receipts int
			if err := pool.QueryRow(ctx, `SELECT
				(SELECT count(*) FROM panel.river_job WHERE queue='memberships'
				 AND kind='membership_reconcile' AND state='available' AND args->>'userId'=$1::text),
				(SELECT count(*) FROM panel.orphan_reconcile_receipts WHERE day_bucket=$2
				 AND subscriber_hash=sha256(uuid_send($1::text::uuid) || int8send($2::bigint)))`, c.id.String(), day).Scan(&pending, &receipts); err != nil {
				t.Fatal(err)
			}
			if pending != c.wantJob || receipts != c.wantJob {
				t.Fatalf("pending membership jobs=%d and receipts=%d, want %d each", pending, receipts, c.wantJob)
			}
		})
	}
}
