package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

const scheduleQueue = "scheduler"

type scheduleRuntime interface {
	Run(context.Context, string, time.Time) error
}

type scheduleSpec struct {
	name         string
	step         int
	offset       int
	calendar     string
	minute, hour int
}

func pollSchedules() []scheduleSpec {
	return []scheduleSpec{
		{name: "node-healthcheck-poll", step: 30},
		{name: "node-stats-poll", step: 30},
		{name: "review-find-expired", step: 30},
		{name: "review-find-exceeded-traffic", step: 45},
	}
}

func standSchedules() []scheduleSpec {
	return append(pollSchedules(),
		scheduleSpec{name: "node-metrics-poll", step: 15},
		scheduleSpec{name: "reset-traffic-daily", calendar: "day", minute: 5},
		scheduleSpec{name: "reset-traffic-monthly-rolling", calendar: "day", minute: 10},
		scheduleSpec{name: "reset-traffic-weekly", calendar: "monday", minute: 15},
		scheduleSpec{name: "reset-traffic-monthly", calendar: "first", minute: 20},
		scheduleSpec{name: "prune-node-minute-traffic", calendar: "hour", minute: 5},
		scheduleSpec{name: "geo-url-refresh", calendar: "ten"},
		scheduleSpec{name: "reconcile-orphan-users", calendar: "ten"},
		scheduleSpec{name: "core-release-import", calendar: "ten"},
		scheduleSpec{name: "xray-release-import", calendar: "ten"},
		scheduleSpec{name: "node-drawing-check", calendar: "hour", minute: 40},
		scheduleSpec{name: "node-cert-renew", calendar: "hour", minute: 20},
		scheduleSpec{name: "reconcile-core-installations", step: 60},
		scheduleSpec{name: "torrent-observations", step: 30, offset: 15},
		scheduleSpec{name: "prune-history", calendar: "day", hour: 3, minute: 30},
		scheduleSpec{name: "near-limits-digest", calendar: "day", hour: 9, minute: 0},
	)
}

// next implements the seconds field of */N in each UTC minute. In particular,
// */45 means :00, :45, :00, not a series separated by 45 seconds.
func (s scheduleSpec) next(after time.Time) time.Time {
	after = after.UTC()
	if s.calendar == "ten" {
		return after.Truncate(10 * time.Minute).Add(10 * time.Minute)
	}
	if s.calendar == "hour" {
		at := after.Truncate(time.Hour).Add(time.Duration(s.minute) * time.Minute)
		if !at.After(after) {
			at = at.Add(time.Hour)
		}
		return at
	}
	if s.calendar != "" {
		y, m, d := after.Date()
		at := time.Date(y, m, d, s.hour, s.minute, 0, 0, time.UTC)
		for !at.After(after) || (s.calendar == "monday" && at.Weekday() != time.Monday) || (s.calendar == "first" && at.Day() != 1) {
			at = at.AddDate(0, 0, 1)
		}
		return at
	}
	minute := after.Truncate(time.Minute)
	for second := s.offset; second < 60; second += s.step {
		at := minute.Add(time.Duration(second) * time.Second)
		if at.After(after) {
			return at
		}
	}
	return minute.Add(time.Minute + time.Duration(s.offset)*time.Second)
}

type scheduledOperation struct {
	Name        string    `json:"name"`
	ScheduledAt time.Time `json:"scheduledAt"`
}

func (scheduledOperation) Kind() string { return "scheduled_operation" }

type scheduleWorker struct {
	river.WorkerDefaults[scheduledOperation]
	runtime scheduleRuntime
}

func (w *scheduleWorker) Work(ctx context.Context, job *river.Job[scheduledOperation]) error {
	// River may reschedule a retry; its row's ScheduledAt is not the poll's identity.
	args := job.Args
	for _, spec := range standSchedules() {
		if spec.name == args.Name && !args.ScheduledAt.IsZero() && spec.next(args.ScheduledAt.Add(-time.Nanosecond)).Equal(args.ScheduledAt) {
			if err := w.runtime.Run(ctx, args.Name, args.ScheduledAt.UTC()); err != nil {
				return fmt.Errorf("run scheduled %s: %w", spec.name, err)
			}
			return nil
		}
	}
	return fmt.Errorf("refuse schedule: %w", river.JobCancel(errors.New("invalid stand scheduler job")))
}

// nextScheduleBatch queues only the next wall-clock boundary. Multiple stand
// replicas insert the same immutable args, so River admits a single job per slot.
func nextScheduleBatch(after time.Time) (time.Time, []river.InsertManyParams) {
	var first time.Time
	jobs := make([]river.InsertManyParams, 0, len(standSchedules()))
	for _, spec := range standSchedules() {
		at := spec.next(after)
		if first.IsZero() || at.Before(first) {
			first = at
			jobs = jobs[:0]
		}
		if at.Equal(first) {
			jobs = append(jobs, river.InsertManyParams{Args: scheduledOperation{Name: spec.name, ScheduledAt: at}, InsertOpts: &river.InsertOpts{Queue: scheduleQueue, ScheduledAt: at, UniqueOpts: river.UniqueOpts{ByArgs: true}}})
		}
	}
	return first, jobs
}

func scheduleClient(pool *pgxpool.Pool, logger *slog.Logger, runtime scheduleRuntime) (*river.Client[pgx.Tx], error) {
	if runtime == nil {
		return nil, errors.New("stand scheduler requires a runtime")
	}
	workers := river.NewWorkers()
	river.AddWorker(workers, &scheduleWorker{runtime: runtime})
	queues := map[string]river.QueueConfig{scheduleQueue: {MaxWorkers: 1}}
	if runner, ok := runtime.(scheduledNodeHealthRuntime); ok {
		addScheduledNodeHealthWorker(workers, runner)
		queues[scheduledNodeHealthQueue] = river.QueueConfig{MaxWorkers: scheduledNodeHealthConcurrency}
	}
	if runner, ok := runtime.(metricRuntime); ok {
		river.AddWorker(workers, &metricWorker{r: runner})
		queues[metricsPollQueue] = river.QueueConfig{MaxWorkers: 8}
	}
	periodic, err := registerGREWorker(pool, logger, workers, queues)
	if err != nil {
		return nil, err
	}
	if _, ok := runtime.(*standScheduleRuntime); ok {
		periodic = append(periodic, registerAddressInventoryWorker(pool, workers, queues))
		periodic = append(periodic, registerPersonalSourceWorker(pool, workers, queues))
		periodic = append(periodic, RegisterDedicatedExpiryWorker(pool, workers, queues))
		periodic = append(periodic, registerAWGDevicesWorker(pool, workers, queues))
		periodic = append(periodic, RegisterAWGPortCleanupWorker(pool, workers, queues))
		periodic = append(periodic, registerNativeGRERecoveryWorker(pool, workers, queues))
		periodic = append(periodic, registerAWGPeerWorker(pool, workers, queues))
	}
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: schema.StandSchedulerSchema, Logger: logger, Workers: workers, Queues: queues, PeriodicJobs: periodic})
	if err != nil {
		return nil, fmt.Errorf("initialize stand scheduler: %w", err)
	}
	return client, nil
}

// RunScheduledWorker runs the explicitly selected stand role. Committed slots
// survive restarts. Time spent offline creates no synthetic samples for missed polls.
func RunScheduledWorker(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, runtime scheduleRuntime) error {
	client, err := scheduleClient(pool, logger, runtime)
	if err != nil {
		return err
	}
	if err = client.Start(ctx); err != nil {
		return fmt.Errorf("start stand scheduler: %w", err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if stopErr := client.StopAndCancel(stop); stopErr != nil && logger != nil {
			logger.Error("stop stand scheduler", "error", stopErr)
		}
	}()
	for ctx.Err() == nil {
		at, jobs := nextScheduleBatch(time.Now())
		if _, err = client.InsertMany(ctx, jobs); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("enqueue stand scheduler slot: %w", err)
		}
		timer := time.NewTimer(time.Until(at))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil
		}
	}
	return nil
}
