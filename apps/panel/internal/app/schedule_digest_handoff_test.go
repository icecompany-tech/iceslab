package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

// Only the digest is admitted to the fixture. Pause after the production
// handler commits the notification but before River can complete the slot.
type handoffDigestRuntime struct {
	runtime   *standScheduleRuntime
	slot      time.Time
	committed chan struct{}
}

func (r handoffDigestRuntime) Run(ctx context.Context, name string, slot time.Time) error {
	if name != "near-limits-digest" || !slot.Equal(r.slot) {
		return errors.New("unexpected calendar operation")
	}
	if err := r.runtime.Run(ctx, name, slot); err != nil {
		return err
	}
	if r.committed != nil {
		select {
		case r.committed <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

// The scheduler and notifications use distinct River schemas. A leader change
// in panel_scheduler must not enqueue another copy in panel.
func TestScheduleDigestHandoff(t *testing.T) {
	dsn := os.Getenv("ICESLAB_DIGEST_HANDOFF_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated iceslab_digest_handoff_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_digest_handoff_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected isolated loopback database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	connect := func() *pgxpool.Pool {
		t.Helper()
		cfg, err := pgxpool.ParseConfig(dsn + "?sslmode=disable")
		if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || len(cfg.ConnConfig.Fallbacks) != 0 {
			t.Fatal("unexpected connection settings")
		}
		db, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal("connect to fixture")
		}
		t.Cleanup(db.Close)
		return db
	}
	db := connect()
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../db/migrations"), log); err != nil {
		t.Fatal("bootstrap handoff fixture")
	}
	var empty bool
	if db.QueryRow(ctx, `SELECT current_database()='iceslab_digest_handoff_test'
 AND NOT EXISTS(SELECT FROM users)
 AND NOT EXISTS(SELECT FROM panel.river_job)
 AND NOT EXISTS(SELECT FROM panel_scheduler.river_job)
 AND NOT EXISTS(SELECT FROM panel_scheduler.river_leader)`).Scan(&empty) != nil || !empty {
		t.Fatal("expected empty handoff fixture")
	}
	now := time.Now().UTC()
	slot := time.Date(now.Year(), now.Month(), now.Day()-1, 9, 0, 0, 0, time.UTC)
	id := uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,enabled_protocols,updated_at,hwid_device_limit,expire_at,status)
 VALUES($1,$2,'firstsample',$3,'test','test','test','test',$1,'["xray"]',now(),1,$4,'active')`, id, id.String()[:8], uuid.NewString(), slot.Add(time.Hour)); err != nil {
		t.Fatal("seed near expiry")
	}
	client := func(committed chan struct{}) *river.Client[pgx.Tx] {
		t.Helper()
		pool := connect()
		writers, err := newUserManagementWriter(pool, settings.Notifications{TelegramToken: "local-fixture", TelegramChat: "local-recipient"}, log)
		if err != nil {
			t.Fatal("create scheduler writers")
		}
		c, err := scheduleClient(pool, log, handoffDigestRuntime{runtime: &standScheduleRuntime{pool: pool, writers: writers, logger: log}, slot: slot, committed: committed})
		if err != nil {
			t.Fatal("create schedule client")
		}
		return c
	}
	start := func(c *river.Client[pgx.Tx]) func() {
		t.Helper()
		if c.Start(ctx) != nil {
			t.Fatal("start scheduler")
		}
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			end, done := context.WithTimeout(context.Background(), 8*time.Second)
			defer done()
			if c.StopAndCancel(end) != nil {
				t.Error("stop scheduler")
			}
			stopped = true
		}
		t.Cleanup(stop)
		for {
			var elected bool
			if db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM panel_scheduler.river_leader WHERE leader_id=$1 AND expires_at>clock_timestamp())`, c.ID()).Scan(&elected) != nil {
				t.Fatal("read scheduler leader")
			}
			if elected {
				return stop
			}
			select {
			case <-ctx.Done():
				t.Fatal("missing scheduler election")
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	submit := func(c *river.Client[pgx.Tx], zone *time.Location, duplicate bool) int64 {
		t.Helper()
		at, batch := nextScheduleBatch(slot.Add(-time.Second).In(zone))
		var items []river.InsertManyParams
		for _, job := range batch {
			if job.Args.(scheduledOperation).Name == "near-limits-digest" {
				items = append(items, job)
			}
		}
		if !at.Equal(slot) || len(items) != 1 {
			t.Fatal("missing UTC digest boundary")
		}
		result, err := c.InsertMany(ctx, items)
		if err != nil || len(result) != 1 || result[0].UniqueSkippedAsDuplicate != duplicate || result[0].Job == nil {
			t.Fatal("wrong calendar deduplication")
		}
		return result[0].Job.ID
	}
	committed := make(chan struct{})
	a := client(committed)
	stopA := start(a)
	jobID := submit(a, time.UTC, false)
	select {
	case <-committed:
	case <-ctx.Done():
		t.Fatal("missing notification commit")
	}
	snapshot := func() int64 {
		t.Helper()
		var job int64
		var ok bool
		if db.QueryRow(ctx, `SELECT coalesce(min(id),0), count(*)=1 AND bool_and(queue='notifications' AND kind='near_limits_digest' AND state='available' AND attempt=0 AND args->>'day'=$1 AND args->>'text' LIKE '%firstsample%' AND args->>'text' NOT LIKE '%secondsample%') FROM panel.river_job`, slot.Format(time.DateOnly)).Scan(&job, &ok) != nil || !ok || job <= 0 {
			t.Fatal("expected one original digest")
		}
		return job
	}
	digestID := snapshot()
	stopA()
	// River returns interrupted work to available without consuming a retry.
	// attempted_by retains the first worker even though attempt resets.
	var interrupted bool
	if db.QueryRow(ctx, `SELECT state='available' AND attempt=0 AND attempted_by=ARRAY[$2]::text[] AND coalesce(cardinality(errors),0)=0 AND finalized_at IS NULL FROM panel_scheduler.river_job WHERE id=$1`, jobID, a.ID()).Scan(&interrupted) != nil || !interrupted {
		t.Fatal("missing interrupted calendar job")
	}
	if cmd, err := db.Exec(ctx, "UPDATE users SET username='secondsample' WHERE id=$1", id); err != nil || cmd.RowsAffected() != 1 {
		t.Fatal("update fixture between executors")
	}
	b := client(nil)
	if a.ID() == b.ID() {
		t.Fatal("clients share identity")
	}
	zone := time.FixedZone("UTC-10", -10*3600)
	if submit(b, zone, true) != jobID {
		t.Fatal("new replica replaced slot")
	}
	stopB := start(b)
	for {
		var completed bool
		if db.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(id=$1 AND state='completed' AND attempt=1 AND attempted_by=ARRAY[$2,$3]::text[] AND coalesce(cardinality(errors),0)=0 AND finalized_at IS NOT NULL) FROM panel_scheduler.river_job WHERE kind='scheduled_operation'`, jobID, a.ID(), b.ID()).Scan(&completed) != nil {
			t.Fatal("read restored calendar job")
		}
		if completed {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("missing second executor completion")
		case <-time.After(25 * time.Millisecond):
		}
	}
	stopB()
	if submit(a, time.UTC, true) != jobID || snapshot() != digestID {
		t.Fatal("late replica duplicated digest")
	}
}
