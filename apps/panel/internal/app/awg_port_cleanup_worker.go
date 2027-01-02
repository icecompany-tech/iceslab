package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const (
	portCleanupQueue    = "awg_port_cleanup"
	portCleanupLimit    = 16
	portCleanupInterval = 5 * time.Second
	portAttemptBudget   = 1800 * time.Millisecond
	portCommandBudget   = 1200 * time.Millisecond
)

type portCleanupArgs struct{}

func (portCleanupArgs) Kind() string { return portCleanupQueue }

type portCleanupWorker struct {
	river.WorkerDefaults[portCleanupArgs]
	pool           *pgxpool.Pool
	withdraw       bool
	recoverInstall bool
}

func (*portCleanupWorker) Timeout(*river.Job[portCleanupArgs]) time.Duration { return 4 * time.Second }

func (w *portCleanupWorker) Work(ctx context.Context, _ *river.Job[portCleanupArgs]) error {
	// River persists the job error. Never copy agent responses or SQL details.
	// The next periodic pass retries only the still outstanding rows.
	budget := portAttemptBudget
	reconcile := ReconcileAWGPortCleanup
	if w.withdraw {
		budget += portCommandBudget
		reconcile = ReconcileAWGPortWithdrawal
	}
	var failure error
	if w.withdraw && w.recoverInstall {
		sweep, stop := context.WithTimeout(ctx, 400*time.Millisecond)
		_, err := awgports.WithdrawAbandoned(sweep, w.pool)
		stop()
		if err != nil {
			// A failed sweep must not starve withdrawals already queued.
			failure = errors.New("AWG port installation recovery unavailable")
		}
	}
	for range portCleanupLimit {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("AWG port cleanup canceled: %w", err)
		}
		// A slow exit must not leave the next reservation with a fraction
		// of its RPC budget on every pass. Leave it first in line instead.
		deadline, ok := ctx.Deadline()
		if !ok {
			deadline = time.Now().Add(w.Timeout(nil))
		}
		claimUntil := deadline.Add(-budget)
		if !time.Now().Before(claimUntil) {
			break
		}
		claimCtx, release := context.WithDeadline(ctx, claimUntil)
		target, found, err := awgports.ClaimCleanup(claimCtx, w.pool)
		release()
		if err != nil {
			return errors.New("AWG port cleanup queue unavailable")
		}
		if !found {
			break
		}
		attempt, cancel := context.WithTimeout(ctx, budget)
		got, err := reconcile(attempt, w.pool, target.DeviceID, target.ReservationID, target.Revision)
		cancel()
		if err != nil || got != (awgports.Status{Status: "released", Version: target.Revision + 1}) {
			failure = errors.New("AWG port cleanup awaiting confirmation")
		}
	}
	return failure
}

func portCleanupJob() (river.JobArgs, *river.InsertOpts) {
	return portCleanupArgs{}, &river.InsertOpts{Queue: portCleanupQueue, MaxAttempts: 1,
		UniqueOpts: river.UniqueOpts{ByQueue: true, ByState: []rivertype.JobState{
			rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
			rivertype.JobStateRetryable, rivertype.JobStateScheduled,
		}}}
}

// RegisterAWGPortCleanupWorker defaults to read-only receipt collection.
// Only the explicit scheduler opt-in may also request a withdrawal.
// Its schedule is independent of device reconciliation and route refresh.
func RegisterAWGPortCleanupWorker(pool *pgxpool.Pool, workers *river.Workers, queues map[string]river.QueueConfig) *river.PeriodicJob {
	river.AddWorker(workers, &portCleanupWorker{pool: pool, withdraw: os.Getenv("ICESLAB_AWG_PORT_WITHDRAW") == "1", recoverInstall: os.Getenv("ICESLAB_AWG_PORT_RECOVER_INSTALL") == "1"})
	queues[portCleanupQueue] = river.QueueConfig{MaxWorkers: 1}
	return river.NewPeriodicJob(river.PeriodicInterval(portCleanupInterval), portCleanupJob,
		&river.PeriodicJobOpts{ID: portCleanupQueue, RunOnStart: true})
}
