package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

type scheduledMigrationUsageRuntime struct {
	pool    *pgxpool.Pool
	writers *operatorWriters
	logger  *slog.Logger
}

func (r *scheduledMigrationUsageRuntime) Run(ctx context.Context, name string, slot time.Time) error {
	return (&standScheduleRuntime{pool: r.pool, writers: r.writers, logger: r.logger}).Run(ctx, name, slot)
}

type scheduledMigrationUsageState struct {
	xmin, source, status, strategy string
	limit, used, lifetime          int64
	expiry, resetAt                time.Time
}

type scheduledMigrationUsageResetRows struct {
	window, calendar string
}

func scheduledMigrationUsageNamespace(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("T27.16 scheduler test must not run as root")
	}
	for _, ns := range []struct{ kind, env string }{{"net", "ICESLAB_T27_PARENT_NET"}, {"mnt", "ICESLAB_T27_PARENT_MNT"}} {
		parent := os.Getenv(ns.env)
		prefix := ns.kind + ":["
		if !strings.HasPrefix(parent, prefix) || !strings.HasSuffix(parent, "]") {
			t.Fatalf("invalid %s parent namespace", ns.kind)
		}
		parentInode, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(parent, prefix), "]"), 10, 64)
		if err != nil || parentInode == 0 {
			t.Fatalf("invalid %s parent namespace inode", ns.kind)
		}
		current, err := os.Readlink("/proc/self/ns/" + ns.kind)
		if err != nil || current == parent {
			t.Fatalf("T27.16 scheduler test is not isolated from parent %s namespace", ns.kind)
		}
		if !strings.HasPrefix(current, prefix) || !strings.HasSuffix(current, "]") {
			t.Fatalf("invalid current %s namespace", ns.kind)
		}
		currentInode, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(current, prefix), "]"), 10, 64)
		if err != nil || currentInode == 0 || currentInode == parentInode {
			t.Fatalf("T27.16 scheduler test has no distinct %s namespace", ns.kind)
		}
	}
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 1 || interfaces[0].Name != "lo" || interfaces[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("T27.16 scheduler namespace must contain only loopback")
	}
}

func scheduledMigrationUsageRead(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) scheduledMigrationUsageState {
	t.Helper()
	var state scheduledMigrationUsageState
	err := pool.QueryRow(ctx, `
		SELECT t.xmin::text,u.source_id,u.status,u.traffic_limit_strategy,u.traffic_limit_bytes,u.expire_at,
		       t.used_traffic_bytes,t.lifetime_traffic_bytes,t.last_traffic_reset_at
		FROM users u JOIN user_traffic t ON t.user_id=u.id WHERE u.id=$1`, id).
		Scan(&state.xmin, &state.source, &state.status, &state.strategy, &state.limit, &state.expiry,
			&state.used, &state.lifetime, &state.resetAt)
	if err != nil {
		t.Fatal("read migration usage state")
	}
	return state
}

func scheduledMigrationUsageAssertState(t *testing.T, state scheduledMigrationUsageState, source, status, strategy string, limit, used, lifetime int64, expiry, resetAt time.Time) {
	if state.source != source || state.status != status || state.strategy != strategy || state.limit != limit ||
		state.used != used || state.lifetime != lifetime || !state.expiry.Equal(expiry) || !state.resetAt.Equal(resetAt) {
		t.Fatal("migration usage state is not exact")
	}
}

func scheduledMigrationUsageImport(t *testing.T, ctx context.Context, pool *pgxpool.Pool, in metering.UsageTransfer) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin migration usage import")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	changed, err := metering.ImportUsage(ctx, tx, in)
	if err != nil || !changed {
		t.Fatal("migration usage import did not change the staged row")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("commit migration usage import")
	}
}

func scheduledMigrationUsageReplay(t *testing.T, ctx context.Context, pool *pgxpool.Pool, in metering.UsageTransfer) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin migration usage replay")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var before, after scheduledMigrationUsageState
	var id uuid.UUID
	if err := tx.QueryRow(ctx, "SELECT user_id FROM user_traffic WHERE user_id=$1", in.UserID).Scan(&id); err != nil {
		t.Fatal("read migration usage replay row")
	}
	if id != in.UserID {
		t.Fatal("migration usage replay selected the wrong user")
	}
	if err := tx.QueryRow(ctx, `
		SELECT xmin::text,used_traffic_bytes,lifetime_traffic_bytes,last_traffic_reset_at
		FROM user_traffic WHERE user_id=$1`, in.UserID).Scan(&before.xmin, &before.used, &before.lifetime, &before.resetAt); err != nil {
		t.Fatal("read migration usage replay before")
	}
	changed, err := metering.ImportUsage(ctx, tx, in)
	if err != nil || changed {
		t.Fatal("migration usage replay was not idempotent")
	}
	if err := tx.QueryRow(ctx, `
		SELECT xmin::text,used_traffic_bytes,lifetime_traffic_bytes,last_traffic_reset_at
		FROM user_traffic WHERE user_id=$1`, in.UserID).Scan(&after.xmin, &after.used, &after.lifetime, &after.resetAt); err != nil {
		t.Fatal("read migration usage replay after")
	}
	if before.xmin != after.xmin || before.used != after.used || before.lifetime != after.lifetime || !before.resetAt.Equal(after.resetAt) {
		t.Fatal("migration usage replay wrote the staged row")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("commit migration usage replay")
	}
}

func scheduledMigrationUsageRun(t *testing.T, ctx context.Context, client *river.Client[pgx.Tx], slot time.Time) int64 {
	jobCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	inserted, err := client.Insert(jobCtx, scheduledOperation{Name: "reset-traffic-daily", ScheduledAt: slot}, &river.InsertOpts{Queue: scheduleQueue, ScheduledAt: slot})
	if err != nil || inserted.Job == nil {
		t.Fatal("enqueue migration usage scheduled operation")
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		job, err := client.JobGet(jobCtx, inserted.Job.ID)
		if err != nil {
			t.Fatal("read migration usage River job")
		}
		if job.State == rivertype.JobStateCompleted {
			var args scheduledOperation
			if json.Unmarshal(job.EncodedArgs, &args) != nil || job.Attempt != 1 || len(job.Errors) != 0 || job.Queue != scheduleQueue || job.Kind != "scheduled_operation" || !job.ScheduledAt.Equal(slot) || args.Name != "reset-traffic-daily" || !args.ScheduledAt.Equal(slot) {
				t.Fatal("migration usage River job completed with retries or errors")
			}
			return inserted.Job.ID
		}
		if job.State == rivertype.JobStateCancelled || job.State == rivertype.JobStateDiscarded || len(job.Errors) != 0 {
			t.Fatal("migration usage River job failed")
		}
		select {
		case <-jobCtx.Done():
			t.Fatal("migration usage River job did not complete")
		case <-ticker.C:
		}
	}
}

func scheduledMigrationUsageStop(t *testing.T, client *river.Client[pgx.Tx]) {
	stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.StopAndCancel(stopCtx); err != nil {
		t.Fatal("stop migration usage River client")
	}
}

func scheduledMigrationUsageNotifications(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) []int64 {
	t.Helper()
	var previous []int64
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(array_agg((args->>'previousUsedBytes')::bigint ORDER BY id), '{}'::bigint[])
		FROM panel.river_job
		WHERE kind='user_notification' AND args->>'event'='user.traffic-reset' AND args->>'userId'=$1`, id.String()).Scan(&previous); err != nil {
		t.Fatal("read migration usage notifications")
	}
	return previous
}

func scheduledMigrationUsageResetSnapshot(t *testing.T, ctx context.Context, pool *pgxpool.Pool) scheduledMigrationUsageResetRows {
	t.Helper()
	var snapshot scheduledMigrationUsageResetRows
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(jsonb_agg(jsonb_build_array(strategy,slot,last_user_id,completed,xmin::text) ORDER BY strategy)::text,'[]')
		FROM panel.traffic_reset_windows`).Scan(&snapshot.window); err != nil {
		t.Fatal("snapshot migration usage reset windows")
	}
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(jsonb_agg(jsonb_build_array(encode(user_hash,'hex'),applied_at,xmin::text) ORDER BY user_hash)::text,'[]')
		FROM panel.traffic_calendar_reset_times`).Scan(&snapshot.calendar); err != nil {
		t.Fatal("snapshot migration usage calendar reset times")
	}
	return snapshot
}

func scheduledMigrationUsageCalendar(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) (int, time.Time) {
	t.Helper()
	var count int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM panel.traffic_calendar_reset_times
		WHERE user_hash=sha256(uuid_send($1::uuid))`, id).Scan(&count); err != nil {
		t.Fatal("read migration usage calendar count")
	}
	if count == 0 {
		return 0, time.Time{}
	}
	if count != 1 {
		t.Fatal("migration usage calendar has duplicate rows")
	}
	var applied time.Time
	if err := pool.QueryRow(ctx, `
		SELECT applied_at FROM panel.traffic_calendar_reset_times
		WHERE user_hash=sha256(uuid_send($1::uuid))`, id).Scan(&applied); err != nil {
		t.Fatal("read migration usage calendar timestamp")
	}
	return count, applied
}

func scheduledMigrationUsageAssertWindow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, slot time.Time, first, second uuid.UUID) {
	t.Helper()
	var gotSlot time.Time
	var lastUser uuid.UUID
	var completed bool
	if err := pool.QueryRow(ctx, `
		SELECT slot,completed,last_user_id FROM panel.traffic_reset_windows
		WHERE strategy='day' AND slot=$1`, slot).Scan(&gotSlot, &completed, &lastUser); err != nil {
		t.Fatal("read migration usage reset window")
	}
	var wantLast uuid.UUID
	if err := pool.QueryRow(ctx, "SELECT GREATEST($1::uuid,$2::uuid)", first, second).Scan(&wantLast); err != nil {
		t.Fatal("read migration usage reset window owner")
	}
	if !gotSlot.Equal(slot) || !completed || lastUser != wantLast {
		t.Fatal("migration usage reset window is not exact")
	}
}

func TestScheduledMigrationUsagePostgres(t *testing.T) {
	if os.Getenv("ICESLAB_T27_SCHEDULER") != "1" {
		t.Skip("requires ICESLAB_T27_SCHEDULER=1")
	}
	scheduledMigrationUsageNamespace(t)
	raw := os.Getenv("ICESLAB_QUOTA_CUTOVER_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("ICESLAB_QUOTA_CUTOVER_TEST_DATABASE_URL is required with ICESLAB_T27_SCHEDULER=1")
	}
	t.Setenv("ICESLAB_POLL_LOSS_TEST_DATABASE_URL", raw)
	dsn := pollFixtureDSN(t) + "?sslmode=disable"
	ctx, cancel := context.WithTimeout(t.Context(), 110*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pre, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open migration usage fixture")
	}
	var fresh bool
	err = pre.QueryRow(ctx, `SELECT current_database()='iceslab_poll_loss_test'
		AND current_setting('server_version_num')::int / 10000 = 16
		AND to_regclass('public.users') IS NULL
		AND to_regclass('panel.river_job') IS NULL
		AND to_regclass('panel_scheduler.river_job') IS NULL
		AND NOT EXISTS (
			SELECT FROM pg_namespace n
			WHERE n.nspname NOT IN ('public','information_schema') AND left(n.nspname,3) <> 'pg_')
		AND NOT EXISTS (
			SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
			WHERE n.nspname = 'public')
		AND NOT EXISTS (
			SELECT FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
			WHERE n.nspname = 'public')
		AND NOT EXISTS (
			SELECT FROM pg_type ty JOIN pg_namespace n ON n.oid=ty.typnamespace
			WHERE n.nspname = 'public')`).Scan(&fresh)
	pre.Close()
	if err != nil || !fresh {
		t.Fatal("expected an empty migration usage fixture")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../db/migrations"), logger); err != nil {
		t.Fatal("bootstrap migration usage fixture")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open bootstrapped migration usage fixture")
	}
	activeClients := make([]*river.Client[pgx.Tx], 0, 2)
	t.Cleanup(func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for _, client := range activeClients {
			if err := client.StopAndCancel(stopCtx); err != nil {
				t.Error("stop migration usage River client during cleanup")
			}
		}
		pool.Close()
	})

	slot := time.Date(2026, 12, 14, 0, 5, 0, 0, time.UTC)
	nextSlot := slot.AddDate(0, 0, 1)
	ids := [2]uuid.UUID{uuid.New(), uuid.New()}
	sources := [2]string{"poll-loss-usage-" + ids[0].String(), "poll-loss-usage-" + ids[1].String()}
	limits := [2]int64{1000, 2000}
	expires := [2]time.Time{slot.Add(72 * time.Hour), slot.Add(96 * time.Hour)}
	initial := [2]metering.MigrationUsage{
		{UsedBytes: 41, LifetimeBytes: 141, LastResetAt: &slot},
		{UsedBytes: 13, LifetimeBytes: 113, LastResetAt: ptrScheduledMigrationUsageTime(slot.Add(-24 * time.Hour))},
	}
	for i, id := range ids {
		if _, err := pool.Exec(ctx, `
			INSERT INTO users(id,short_id,username,source_id,status,expire_at,traffic_limit_bytes,traffic_limit_strategy,
				subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,created_at,updated_at)
			VALUES($1,$2,$3,$4,'disabled',$5,$6,'day',$7,'fixture','fixture','fixture','fixture',$1,$8,$8)`,
			id, id.String()[:16], "poll-loss-usage-"+id.String(), sources[i], expires[i], limits[i], uuid.NewString(), slot.Add(-2*time.Hour)); err != nil {
			t.Fatal("seed migration usage user")
		}
	}
	transfers := [2]metering.UsageTransfer{}
	for i, id := range ids {
		transfers[i] = metering.UsageTransfer{
			UserID: id, SourceID: sources[i], LimitBytes: &limits[i], Strategy: "day",
			Before: metering.MigrationUsage{}, After: initial[i],
		}
		scheduledMigrationUsageImport(t, ctx, pool, transfers[i])
	}
	for i := range transfers {
		scheduledMigrationUsageReplay(t, ctx, pool, transfers[i])
	}
	if _, err := pool.Exec(ctx, "UPDATE users SET status='active',updated_at=$2 WHERE id=ANY($1::uuid[])", ids[:], slot.Add(-time.Hour)); err != nil {
		t.Fatal("enable migration usage users")
	}
	for i, id := range ids {
		scheduledMigrationUsageAssertState(t, scheduledMigrationUsageRead(t, ctx, pool, id), sources[i], "active", "day", limits[i], initial[i].UsedBytes, initial[i].LifetimeBytes, expires[i], *initial[i].LastResetAt)
	}

	writers, err := newUserManagementWriter(pool, settings.Notifications{WebhookURLs: []string{"http://127.0.0.1:9/migration-usage"}}, logger)
	if err != nil {
		t.Fatal("initialize migration usage writers")
	}
	setClock := func(at time.Time) {
		writers.UserWriter = users.NewUserWriter(pool, userUpdateEffects{nodes: writers.nodes, notifications: writers.notifications, logger: logger}, kernel.FixedClock(at))
	}
	runtime := &scheduledMigrationUsageRuntime{pool: pool, writers: writers, logger: logger}
	start := func() *river.Client[pgx.Tx] {
		client, err := scheduleClient(pool, logger, runtime)
		if err != nil {
			t.Fatal("initialize migration usage River client")
		}
		activeClients = append(activeClients, client)
		if err := client.Start(ctx); err != nil {
			t.Fatal("start migration usage River client")
		}
		return client
	}
	stopActive := func(client *river.Client[pgx.Tx]) {
		scheduledMigrationUsageStop(t, client)
		for i, active := range activeClients {
			if active == client {
				activeClients = append(activeClients[:i], activeClients[i+1:]...)
				return
			}
		}
	}

	setClock(slot.Add(time.Second))
	client := start()
	firstJobID := scheduledMigrationUsageRun(t, ctx, client, slot)
	scheduledMigrationUsageAssertWindow(t, ctx, pool, slot, ids[0], ids[1])
	firstA := scheduledMigrationUsageRead(t, ctx, pool, ids[0])
	firstB := scheduledMigrationUsageRead(t, ctx, pool, ids[1])
	if firstA.xmin == "" || firstB.xmin == "" {
		t.Fatal("migration usage rows lost their revision")
	}
	scheduledMigrationUsageAssertState(t, firstA, sources[0], "active", "day", limits[0], 41, 141, expires[0], slot)
	scheduledMigrationUsageAssertState(t, firstB, sources[1], "active", "day", limits[1], 0, 113, expires[1], slot)
	if count, applied := scheduledMigrationUsageCalendar(t, ctx, pool, ids[0]); count != 0 || !applied.IsZero() {
		t.Fatal("A received a first-slot calendar reset marker")
	}
	if count, applied := scheduledMigrationUsageCalendar(t, ctx, pool, ids[1]); count != 1 || !applied.Equal(slot.Add(time.Second)) {
		t.Fatal("B first-slot calendar reset marker is not exact")
	}
	if got := scheduledMigrationUsageNotifications(t, ctx, pool, ids[0]); len(got) != 0 {
		t.Fatal("A received a reset effect despite its imported slot")
	}
	if got := scheduledMigrationUsageNotifications(t, ctx, pool, ids[1]); len(got) != 1 || got[0] != 13 {
		t.Fatal("B did not receive exactly one first-slot reset effect")
	}
	stopActive(client)

	// Synthetic post-import traffic: this models B receiving 13 bytes after the
	// first River reset and before a scheduler restart.
	if _, err := pool.Exec(ctx, "UPDATE user_traffic SET used_traffic_bytes=used_traffic_bytes+13,lifetime_traffic_bytes=lifetime_traffic_bytes+13 WHERE user_id=$1", ids[1]); err != nil {
		t.Fatal("seed post-reset migration usage traffic")
	}
	beforeSameA := scheduledMigrationUsageRead(t, ctx, pool, ids[0])
	beforeSameB := scheduledMigrationUsageRead(t, ctx, pool, ids[1])
	beforeSameReset := scheduledMigrationUsageResetSnapshot(t, ctx, pool)
	setClock(slot.Add(2 * time.Second))
	client = start()
	sameSlotJobID := scheduledMigrationUsageRun(t, ctx, client, slot)
	if sameSlotJobID == firstJobID {
		t.Fatal("same-slot River replay reused the completed job ID")
	}
	sameA := scheduledMigrationUsageRead(t, ctx, pool, ids[0])
	sameB := scheduledMigrationUsageRead(t, ctx, pool, ids[1])
	scheduledMigrationUsageAssertState(t, sameA, sources[0], "active", "day", limits[0], 41, 141, expires[0], slot)
	scheduledMigrationUsageAssertState(t, sameB, sources[1], "active", "day", limits[1], 13, 126, expires[1], slot)
	if sameA.xmin != beforeSameA.xmin || sameB.xmin != beforeSameB.xmin {
		t.Fatal("same-slot River replay changed user_traffic xmin")
	}
	afterSameReset := scheduledMigrationUsageResetSnapshot(t, ctx, pool)
	if afterSameReset != beforeSameReset {
		t.Fatal("same-slot River replay changed reset window or calendar rows")
	}
	if got := scheduledMigrationUsageNotifications(t, ctx, pool, ids[1]); len(got) != 1 || got[0] != 13 {
		t.Fatal("same-slot River replay reset B or duplicated its effect")
	}
	stopActive(client)

	setClock(nextSlot.Add(time.Second))
	client = start()
	nextJobID := scheduledMigrationUsageRun(t, ctx, client, nextSlot)
	if nextJobID == firstJobID || nextJobID == sameSlotJobID {
		t.Fatal("next-slot River job reused a completed job ID")
	}
	scheduledMigrationUsageAssertWindow(t, ctx, pool, nextSlot, ids[0], ids[1])
	nextA := scheduledMigrationUsageRead(t, ctx, pool, ids[0])
	nextB := scheduledMigrationUsageRead(t, ctx, pool, ids[1])
	scheduledMigrationUsageAssertState(t, nextA, sources[0], "active", "day", limits[0], 0, 141, expires[0], nextSlot)
	scheduledMigrationUsageAssertState(t, nextB, sources[1], "active", "day", limits[1], 0, 126, expires[1], nextSlot)
	if count, applied := scheduledMigrationUsageCalendar(t, ctx, pool, ids[0]); count != 1 || !applied.Equal(nextSlot.Add(time.Second)) {
		t.Fatal("A next-slot calendar reset marker is not exact")
	}
	if count, applied := scheduledMigrationUsageCalendar(t, ctx, pool, ids[1]); count != 1 || !applied.Equal(nextSlot.Add(time.Second)) {
		t.Fatal("B next-slot calendar reset marker is not exact")
	}
	if got := scheduledMigrationUsageNotifications(t, ctx, pool, ids[0]); len(got) != 1 || got[0] != 41 {
		t.Fatal("A did not receive exactly one next-slot reset effect")
	}
	if got := scheduledMigrationUsageNotifications(t, ctx, pool, ids[1]); len(got) != 2 || got[0] != 13 || got[1] != 13 {
		t.Fatal("B did not receive exactly one effect per reset")
	}

	beforeNextReplayReset := scheduledMigrationUsageResetSnapshot(t, ctx, pool)
	nextReplayJobID := scheduledMigrationUsageRun(t, ctx, client, nextSlot)
	if nextReplayJobID == nextJobID {
		t.Fatal("next-slot replay reused the completed job ID")
	}
	nextReplayA := scheduledMigrationUsageRead(t, ctx, pool, ids[0])
	nextReplayB := scheduledMigrationUsageRead(t, ctx, pool, ids[1])
	scheduledMigrationUsageAssertState(t, nextReplayA, sources[0], "active", "day", limits[0], 0, 141, expires[0], nextSlot)
	scheduledMigrationUsageAssertState(t, nextReplayB, sources[1], "active", "day", limits[1], 0, 126, expires[1], nextSlot)
	if nextReplayA.xmin != nextA.xmin || nextReplayB.xmin != nextB.xmin {
		t.Fatal("next-slot River replay changed user_traffic xmin")
	}
	afterNextReplayReset := scheduledMigrationUsageResetSnapshot(t, ctx, pool)
	if afterNextReplayReset != beforeNextReplayReset {
		t.Fatal("next-slot River replay changed reset window or calendar rows")
	}
	if got := scheduledMigrationUsageNotifications(t, ctx, pool, ids[0]); len(got) != 1 {
		t.Fatal("next-slot replay duplicated A's reset effect")
	}
	if got := scheduledMigrationUsageNotifications(t, ctx, pool, ids[1]); len(got) != 2 {
		t.Fatal("next-slot replay duplicated B's reset effect")
	}
	jobIDs := []int64{firstJobID, sameSlotJobID, nextJobID, nextReplayJobID}
	for i := range jobIDs {
		for j := i + 1; j < len(jobIDs); j++ {
			if jobIDs[i] == jobIDs[j] {
				t.Fatal("migration usage River jobs did not receive distinct IDs")
			}
		}
	}
	stopActive(client)
}

func ptrScheduledMigrationUsageTime(at time.Time) *time.Time {
	return &at
}
