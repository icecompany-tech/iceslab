package app

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func TestAWGPortCleanupWorkerRegistration(t *testing.T) {
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	if RegisterAWGPortCleanupWorker(nil, workers, queues) == nil || len(queues) != 1 || queues["awg_port_cleanup"].MaxWorkers != 1 {
		t.Fatal("missing independent port cleanup queue")
	}
	w := &portCleanupWorker{}
	if river.AddWorkerSafely(workers, w) == nil {
		t.Fatal("worker not registered")
	}
	args, opts := portCleanupJob()
	if args.Kind() != "awg_port_cleanup" || opts.Queue != args.Kind() || opts.MaxAttempts != 1 || !opts.UniqueOpts.ByQueue || opts.UniqueOpts.ExcludeKind ||
		!slices.Equal(opts.UniqueOpts.ByState, []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled}) {
		t.Fatal("cleanup must be unique across unfinished jobs")
	}
	if portAttemptBudget != 1800*time.Millisecond || portCommandBudget <= 0 || portAttemptBudget+portCommandBudget >= w.Timeout(nil) {
		t.Fatal("withdrawal leaves no independent receipt budget")
	}
	if portCleanupInterval != 5*time.Second || w.Timeout(nil) <= 0 || w.Timeout(nil) >= portCleanupInterval {
		t.Fatal("cleanup budget exceeds interval")
	}
	if err := w.Work(t.Context(), nil); err == nil || err.Error() != "AWG port cleanup queue unavailable" {
		t.Fatal("missing store accepted or diagnostics exposed")
	}
}

func TestAWGPortArmWindow(t *testing.T) {
	start := time.Now()
	w := newPortArmWindow(start, start.Add(29*time.Second).Unix())
	if w.beforeMS != start.Add(time.Second).UnixMilli() || !w.live(start) || w.live(w.end) {
		t.Fatal("bad ARM deadline")
	}
	// Model the two clocks diverging without changing the host clock.
	w.end = start.Add(100 * time.Millisecond)
	if w.live(start.Add(101 * time.Millisecond)) {
		t.Fatal("wall rollback extended the local deadline")
	}
	w.end = start.Add(2 * time.Second)
	if w.live(start.Add(time.Second)) {
		t.Fatal("elapsed budget overrode UTC cutoff")
	}
	end := start.Truncate(time.Second).Add(time.Second)
	short := newPortArmWindow(end.Add(-700*time.Millisecond), end.Unix())
	if short.beforeMS != end.UnixMilli() || !short.live(end.Add(-time.Millisecond)) || short.live(end) {
		t.Fatal("earlier route deadline lost")
	}
}

func TestAWGPortInstallWorkerRegistration(t *testing.T) {
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	pool := &pgxpool.Pool{}
	observe := func(context.Context, awgports.PortChallenge) ([]awgports.PortObservation, error) {
		return nil, awgports.ErrChanged
	}
	if RegisterAWGPortInstallWorker(pool, workers, queues, nil) == nil || RegisterAWGPortInstallWorker(nil, workers, queues, observe) == nil || len(queues) != 0 {
		t.Fatal("missing trusted observer or pool enabled installation")
	}
	if RegisterAWGPortInstallWorker(pool, workers, queues, observe) != nil || queues["awg_port_install"].MaxWorkers != 2 || len(queues) != 1 || RegisterAWGPortInstallWorker(pool, workers, queues, observe) == nil {
		t.Fatal("installation registration")
	}
	a := portInstallArgs{Device: uuid.New(), Reservation: uuid.New()}
	opts := a.InsertOpts()
	if opts.Queue != "awg_port_install" || a.Kind() != opts.Queue || opts.MaxAttempts != 1 || !opts.UniqueOpts.ByArgs || !opts.UniqueOpts.ByQueue {
		t.Fatal("installation retry or queue isolation")
	}
	w := &portInstallWorker{pool: pool, observe: observe}
	j := &river.Job[portInstallArgs]{JobRow: &rivertype.JobRow{Attempt: 2, MaxAttempts: 1, Queue: opts.Queue}, Args: a}
	if w.Work(t.Context(), j) == nil || w.Timeout(nil) >= 12*time.Second {
		t.Fatal("repeat dispatch or missing recovery margin")
	}
	j.Attempt = 1
	j.Args.Device = uuid.Nil
	if w.Work(t.Context(), j) == nil || ScheduleAWGPortInstall(t.Context(), nil, nil, a.Device, a.Reservation) == nil {
		t.Fatal("invalid installation accepted")
	}
}
