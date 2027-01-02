package app

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

const dedicatedExpiryQueue = "dedicated_lease_expire"

type dedicatedExpiryArgs struct{}

func (dedicatedExpiryArgs) Kind() string { return dedicatedExpiryQueue }

type dedicatedExpiryWorker struct {
	river.WorkerDefaults[dedicatedExpiryArgs]
	store *exitrights.Store
}

func (w *dedicatedExpiryWorker) Work(ctx context.Context, _ *river.Job[dedicatedExpiryArgs]) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if _, err := w.store.ExpireDueDedicated(ctx); err != nil {
		// River persists errors. Do not copy SQL details or lease identifiers.
		return errors.New("dedicated lease expiry failed")
	}
	return nil
}

// RegisterDedicatedExpiryWorker couples the production worker and its
// periodic schedule, including when this queue is run in isolation.
func RegisterDedicatedExpiryWorker(pool *pgxpool.Pool, workers *river.Workers, queues map[string]river.QueueConfig) *river.PeriodicJob {
	river.AddWorker(workers, &dedicatedExpiryWorker{store: exitrights.NewStore(pool)})
	queues[dedicatedExpiryQueue] = river.QueueConfig{MaxWorkers: 1}
	return river.NewPeriodicJob(river.PeriodicInterval(5*time.Second), func() (river.JobArgs, *river.InsertOpts) {
		return dedicatedExpiryArgs{}, &river.InsertOpts{Queue: dedicatedExpiryQueue, MaxAttempts: 1,
			UniqueOpts: river.UniqueOpts{ByQueue: true, ByState: []rivertype.JobState{
				rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
				rivertype.JobStateRetryable, rivertype.JobStateScheduled,
			}}}
	}, &river.PeriodicJobOpts{ID: dedicatedExpiryQueue, RunOnStart: true})
}
