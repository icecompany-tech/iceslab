package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

func TestStandScheduleCalendar(t *testing.T) {
	base := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
	all := []string{"node-healthcheck-poll", "node-stats-poll", "review-find-expired", "review-find-exceeded-traffic", "node-metrics-poll"}
	torrent := "torrent-observations"
	for _, tc := range []struct {
		after, at time.Duration
		want      []string
	}{
		{-time.Nanosecond, 0, append(append([]string{}, all...), "reconcile-core-installations")},
		{0, 15 * time.Second, append(all[4:], torrent)},
		{30*time.Second - time.Nanosecond, 30 * time.Second, append(append([]string{}, all[:3]...), all[4:]...)},
		{30 * time.Second, 45 * time.Second, append(append([]string{}, all[3:]...), torrent)},
		{45*time.Second - time.Nanosecond, 45 * time.Second, append(append([]string{}, all[3:]...), torrent)},
		{45 * time.Second, 60 * time.Second, append(append(append(append(append(append([]string{}, all...), "geo-url-refresh"), "reconcile-orphan-users"), "core-release-import"), "xray-release-import"), "reconcile-core-installations")},
		{time.Minute, time.Minute + 15*time.Second, append(all[4:], torrent)},
	} {
		at, batch := nextScheduleBatch(base.Add(tc.after).In(time.FixedZone("offset", 9*3600)))
		var got []string
		for _, item := range batch {
			args := item.Args.(scheduledOperation)
			got = append(got, args.Name)
			if args.ScheduledAt.Location() != time.UTC || !args.ScheduledAt.Equal(at) || !item.InsertOpts.ScheduledAt.Equal(at) || !item.InsertOpts.UniqueOpts.ByArgs {
				t.Fatalf("wrong identity for %v", args)
			}
		}
		if !at.Equal(base.Add(tc.at)) || !slices.Equal(got, tc.want) {
			t.Fatalf("after %s: got %v %v, want %s %v", tc.after, at, got, tc.at, tc.want)
		}
	}
}

func TestStandScheduleCronBoundaries(t *testing.T) {
	base := time.Date(2026, 12, 12, 10, 19, 59, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		after time.Time
		want  time.Time
	}{
		{"reconcile-core-installations", base, time.Date(2026, 12, 12, 10, 20, 0, 0, time.UTC)},
		{"reconcile-core-installations", time.Date(2026, 12, 12, 10, 20, 0, 0, time.UTC), time.Date(2026, 12, 12, 10, 21, 0, 0, time.UTC)},
		{"reconcile-core-installations", time.Date(2026, 12, 12, 23, 59, 59, 0, time.UTC), time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)},
		{"node-cert-renew", time.Date(2026, 12, 12, 10, 19, 59, 0, time.UTC), time.Date(2026, 12, 12, 10, 20, 0, 0, time.UTC)},
		{"node-cert-renew", time.Date(2026, 12, 12, 10, 20, 0, 0, time.UTC), time.Date(2026, 12, 12, 11, 20, 0, 0, time.UTC)},
		{"node-drawing-check", time.Date(2026, 12, 12, 10, 39, 59, 0, time.UTC), time.Date(2026, 12, 12, 10, 40, 0, 0, time.UTC)},
		{"node-drawing-check", time.Date(2026, 12, 12, 10, 40, 0, 0, time.UTC), time.Date(2026, 12, 12, 11, 40, 0, 0, time.UTC)},
	} {
		var got time.Time
		for _, spec := range standSchedules() {
			if spec.name == tc.name {
				got = spec.next(tc.after)
			}
		}
		if !got.Equal(tc.want) {
			t.Fatalf("%s after %s: got %s want %s", tc.name, tc.after, got, tc.want)
		}
	}
}

type scheduleTestRuntime struct {
	calls  chan scheduledOperation
	failAt time.Time
	failed bool
}

func (r *scheduleTestRuntime) Run(ctx context.Context, name string, at time.Time) error {
	select {
	case r.calls <- scheduledOperation{Name: name, ScheduledAt: at}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if at.Equal(r.failAt) && !r.failed {
		r.failed = true
		return errors.New("synthetic transient failure")
	}
	return nil
}

func TestStandScheduleRejectsOtherOperations(t *testing.T) {
	r := &scheduleTestRuntime{calls: make(chan scheduledOperation, 1)}
	w := scheduleWorker{runtime: r}
	for _, args := range []scheduledOperation{
		{Name: "prune-history", ScheduledAt: time.Unix(0, 0).UTC()},
		{Name: "review-find-exceeded-traffic", ScheduledAt: time.Unix(30, 0).UTC()},
		{Name: "node-stats-poll"},
		{Name: "node-cert-renew", ScheduledAt: time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)},
		{Name: "node-drawing-check", ScheduledAt: time.Date(2026, 12, 12, 10, 10, 0, 0, time.UTC)},
	} {
		if w.Work(t.Context(), &river.Job[scheduledOperation]{Args: args}) == nil {
			t.Fatalf("unexpected acceptance of %v", args)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("runtime received %d invalid jobs", len(r.calls))
	}
}

type standWitness struct{}

func (standWitness) Kind() string { return "stand_scheduler_isolation_witness" }

type standWitnessWorker struct {
	river.WorkerDefaults[standWitness]
	calls chan struct{}
}

func (w *standWitnessWorker) Work(_ context.Context, _ *river.Job[standWitness]) error {
	select {
	case w.calls <- struct{}{}:
	default:
	}
	return nil
}

// The old schema elects its own leader before starting the new role. Both
// independently schedule work; the stand also retries one delivery with its original slot.
func TestStandSchedulerRiver(t *testing.T) {
	dsn := os.Getenv("ICESLAB_SCHEDULER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a dedicated iceslab_scheduler_test PostgreSQL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_scheduler_test" || u.RawQuery != "" {
		t.Fatal("expected a dedicated iceslab_scheduler_test database on IPv4 loopback")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	for range 2 {
		if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "..", "panel-backend", "prisma", "migrations")), logger); err != nil {
			t.Fatal(err)
		}
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	marks := make(chan struct{}, 5)
	workers := river.NewWorkers()
	river.AddWorker(workers, &standWitnessWorker{calls: marks})
	old, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "panel", Logger: logger, Workers: workers, Queues: map[string]river.QueueConfig{"scheduler_witness": {MaxWorkers: 1}}, PeriodicJobs: []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(time.Second), func() (river.JobArgs, *river.InsertOpts) {
			return standWitness{}, &river.InsertOpts{Queue: "scheduler_witness"}
		}, &river.PeriodicJobOpts{ID: "test-scheduler-witness", RunOnStart: true}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = old.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		if err := old.StopAndCancel(stop); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-marks:
	case <-ctx.Done():
		t.Fatal("old schema did not elect a leader")
	}

	started := time.Now().UTC()
	// A unique synthetic calendar minute for each run, before the current time.
	var target time.Time
	if err := pool.QueryRow(ctx, `SELECT date_trunc('minute', LEAST(now() - interval '1 day', COALESCE(min((args->>'scheduledAt')::timestamptz) - interval '1 minute',now()))) FROM panel_scheduler.river_job WHERE kind='scheduled_operation'`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	target = target.UTC()
	runtime := &scheduleTestRuntime{calls: make(chan scheduledOperation, 40), failAt: target}
	child, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- RunScheduledWorker(child, pool, logger, runtime) }()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(17 * time.Second):
			t.Error("stand scheduler did not stop")
		}
	}()

	insert, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: schema.StandSchedulerSchema, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	item := scheduledOperation{Name: "node-stats-poll", ScheduledAt: target}
	opts := &river.InsertOpts{Queue: scheduleQueue, UniqueOpts: river.UniqueOpts{ByArgs: true}}
	first, err := insert.Insert(ctx, item, opts)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := insert.Insert(ctx, item, opts)
	if err != nil || !duplicate.UniqueSkippedAsDuplicate || first.Job.ID != duplicate.Job.ID {
		t.Fatalf("one calendar slot should have one row: %v", err)
	}

	seen := make(map[string]bool)
	attempts := 0
	for len(seen) < len(pollSchedules()) || attempts < 2 {
		select {
		case a := <-runtime.calls:
			if a.ScheduledAt.Equal(target) {
				attempts++
				continue
			}
			if !a.ScheduledAt.Before(started) {
				valid := false
				for _, spec := range standSchedules() {
					if a.Name == spec.name && spec.next(a.ScheduledAt.Add(-time.Nanosecond)).Equal(a.ScheduledAt) {
						valid = true
						break
					}
				}
				if !valid {
					t.Fatalf("unexpected calendar job: %v", a)
				}
				for _, spec := range pollSchedules() {
					if a.Name == spec.name {
						seen[a.Name] = true
					}
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out with %v and %d attempts", seen, attempts)
		}
	}
	if attempts != 2 {
		t.Fatalf("expected exactly two attempts, got %d", attempts)
	}
	for {
		var state string
		var n int
		if err := pool.QueryRow(ctx, "SELECT state::text,attempt FROM panel_scheduler.river_job WHERE id=$1", first.Job.ID).Scan(&state, &n); err != nil {
			t.Fatal(err)
		}
		if state == "completed" {
			if n != 2 {
				t.Fatalf("retry completed with %d attempts", n)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("retry never completed")
		case <-time.After(30 * time.Millisecond):
		}
	}
	// Drain old receipts so a new one is necessary to satisfy the check.
	for len(marks) > 0 {
		<-marks
	}
	select {
	case <-marks:
	case <-ctx.Done():
		t.Fatal("the old schema stopped scheduling")
	}
}
