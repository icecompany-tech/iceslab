package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const (
	greJobQueue = "gre_control"
	// Admission remains disabled until external selection and fail-closed
	// behavior pass independent acceptance. Do not expose a config override.
	greWorkerAdmitted = cascades.GREProductionAdmitted
)

type greSweepArgs struct{}

func (greSweepArgs) Kind() string { return "gre_control_sweep" }

type greSweepWorker struct {
	river.WorkerDefaults[greSweepArgs]
	writer    *cascades.Writer
	transport cascades.GREProofPlane
}

func (w *greSweepWorker) Work(ctx context.Context, _ *river.Job[greSweepArgs]) error {
	links, err := w.writer.PendingGRELinks(ctx)
	if err != nil {
		return fmt.Errorf("list GRE work: %w", err)
	}
	var failures []error
	for _, link := range links {
		if ctx.Err() != nil {
			return errors.Join(ctx.Err(), errors.Join(failures...))
		}
		// Failed links remain in PostgreSQL for a subsequent sweep. Process
		// each one independently so it cannot suppress cleanup of the rest.
		if _, err := w.writer.RunGRELinkWithProof(ctx, w.transport, link); err != nil {
			failures = append(failures, fmt.Errorf("process GRE link %s: %w", link, err))
		}
	}
	return errors.Join(failures...)
}

func registerGREWorker(pool *pgxpool.Pool, logger *slog.Logger, workers *river.Workers, queues map[string]river.QueueConfig) ([]*river.PeriodicJob, error) {
	if !greWorkerAdmitted {
		return nil, nil
	}
	effects, err := membership.NewQueue(pool, logger)
	if err != nil {
		return nil, fmt.Errorf("initialize GRE drawing queue: %w", err)
	}
	transport := fleet.NewUserTransport(fleet.NewNodes(pool))
	river.AddWorker(workers, &greSweepWorker{writer: cascades.NewWriter(pool, cascades.WriterDependencies{Effects: effects}), transport: transport})
	queues[greJobQueue] = river.QueueConfig{MaxWorkers: 1}
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(2*time.Second),
		func() (river.JobArgs, *river.InsertOpts) {
			return greSweepArgs{}, &river.InsertOpts{Queue: greJobQueue, UniqueOpts: river.UniqueOpts{
				ByQueue: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending,
					rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled},
			}}
		}, &river.PeriodicJobOpts{ID: "gre-control", RunOnStart: true})}, nil
}
