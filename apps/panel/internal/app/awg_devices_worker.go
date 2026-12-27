package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

const (
	awgDevicesQueue    = "awg_devices_reconcile"
	awgDevicesInterval = 20 * time.Second
	awgDevicesTimeout  = 15 * time.Second
)

var errAWGDevicesReconcile = errors.New("AWG device reconciliation failed")

type awgDevicesArgs struct{}

func (awgDevicesArgs) Kind() string { return awgDevicesQueue }

type awgDevicesWorker struct {
	river.WorkerDefaults[awgDevicesArgs]
	pool *pgxpool.Pool
}

func (w *awgDevicesWorker) Timeout(_ *river.Job[awgDevicesArgs]) time.Duration {
	return awgDevicesTimeout
}

func (w *awgDevicesWorker) Work(ctx context.Context, _ *river.Job[awgDevicesArgs]) error {
	transport := fleet.NewUserTransport(fleet.NewNodes(w.pool))
	defer transport.CloseIdleConnections()
	return ReconcileAWGDevices(ctx, w.pool, transport)
}

// ReconcileAWGDevices runs one bounded pass over durable AWG withdrawal work.
func ReconcileAWGDevices(ctx context.Context, pool *pgxpool.Pool, agent awgdevices.Agent) error {
	if pool == nil || agent == nil {
		return errAWGDevicesReconcile
	}
	ctx, cancel := context.WithTimeout(ctx, awgDevicesTimeout)
	defer cancel()
	if err := awgdevices.NewStore(pool).ReconcileDue(ctx, agent); err != nil {
		if cause := ctx.Err(); cause != nil {
			return fmt.Errorf("AWG device reconciliation interrupted: %w", cause)
		}
		// River persists Work errors. Do not retain agent responses, addresses,
		// or database details in the job or scheduler logs.
		return errAWGDevicesReconcile
	}
	return nil
}

func awgDevicesJob() (river.JobArgs, *river.InsertOpts) {
	return awgDevicesArgs{}, &river.InsertOpts{
		Queue: awgDevicesQueue, MaxAttempts: 1,
		UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{
			rivertype.JobStateAvailable,
			rivertype.JobStatePending,
			rivertype.JobStateRunning,
			rivertype.JobStateRetryable,
			rivertype.JobStateScheduled,
		}},
	}
}

func awgDevicesPeriodicOptions() *river.PeriodicJobOpts {
	return &river.PeriodicJobOpts{ID: awgDevicesQueue, RunOnStart: true}
}

func registerAWGDevicesWorker(pool *pgxpool.Pool, workers *river.Workers, queues map[string]river.QueueConfig) *river.PeriodicJob {
	river.AddWorker(workers, &awgDevicesWorker{pool: pool})
	queues[awgDevicesQueue] = river.QueueConfig{MaxWorkers: 1}
	return river.NewPeriodicJob(river.PeriodicInterval(awgDevicesInterval), awgDevicesJob, awgDevicesPeriodicOptions())
}
