package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const (
	greJobQueue         = "gre_control"
	greSweepListTimeout = time.Second
	greSweepLinkTimeout = 10 * time.Second
	greSweepConcurrency = 4
	// Admission remains disabled until external selection and fail-closed
	// behavior pass independent acceptance. Do not expose a config override.
	greWorkerAdmitted = cascades.GREProductionAdmitted
)

type greSweepArgs struct{}

func (greSweepArgs) Kind() string { return "gre_control_sweep" }

type greSweepWorker struct {
	river.WorkerDefaults[greSweepArgs]
	writer    greSweepWriter
	transport cascades.GREProofPlane
	logger    *slog.Logger
}

type greSweepWriter interface {
	PendingGRELinks(context.Context) ([]uuid.UUID, error)
	RunGRELinkWithProof(context.Context, cascades.GREProofPlane, uuid.UUID) (cascades.GREProgress, error)
}

func (w *greSweepWorker) Work(ctx context.Context, _ *river.Job[greSweepArgs]) error {
	return runGRESweep(ctx, w.writer, w.transport, w.logger, greSweepListTimeout, greSweepLinkTimeout)
}

type greSweepLink struct {
	ordinal int
	link    uuid.UUID
}

func runGRESweep(ctx context.Context, writer greSweepWriter, transport cascades.GREProofPlane, logger *slog.Logger, listTimeout, linkTimeout time.Duration) error {
	listCtx, cancel := context.WithTimeout(ctx, listTimeout)
	links, err := writer.PendingGRELinks(listCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("list GRE work: %w", err)
	}
	unique := make([]greSweepLink, 0, len(links))
	seen := make(map[uuid.UUID]struct{}, len(links))
	for ordinal, link := range links {
		if _, ok := seen[link]; ok {
			continue
		}
		seen[link] = struct{}{}
		unique = append(unique, greSweepLink{ordinal: ordinal + 1, link: link})
	}
	workers := min(greSweepConcurrency, len(unique))
	if workers == 0 {
		return nil
	}
	jobs := make(chan greSweepLink)
	var group sync.WaitGroup
	group.Add(workers)
	for range workers {
		go func() {
			defer group.Done()
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				// Failed links remain durable for a subsequent sweep. Process
				// each one independently so it cannot suppress healthy links.
				linkCtx, cancel := context.WithTimeout(ctx, linkTimeout)
				_, linkErr := writer.RunGRELinkWithProof(linkCtx, transport, job.link)
				cancel()
				if linkErr == nil || ctx.Err() != nil {
					continue
				}
				if logger != nil {
					logger.Warn("GRE link sweep failed", "ordinal", job.ordinal, "reason", greSweepFailureReason(linkErr))
				}
			}
		}()
	}
	for _, job := range unique {
		select {
		case jobs <- job:
		case <-ctx.Done():
			close(jobs)
			group.Wait()
			return fmt.Errorf("GRE sweep canceled while dispatching links: %w", ctx.Err())
		}
	}
	close(jobs)
	group.Wait()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("GRE sweep canceled: %w", err)
	}
	return nil
}

func greSweepFailureReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return "operation_failed"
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
	river.AddWorker(workers, &greSweepWorker{writer: cascades.NewWriter(pool, cascades.WriterDependencies{Effects: effects}), transport: transport, logger: logger})
	queues[greJobQueue] = river.QueueConfig{MaxWorkers: 1}
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(2*time.Second),
		func() (river.JobArgs, *river.InsertOpts) {
			return greSweepArgs{}, &river.InsertOpts{Queue: greJobQueue, MaxAttempts: 1, UniqueOpts: river.UniqueOpts{
				ByQueue: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending,
					rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled},
			}}
		}, &river.PeriodicJobOpts{ID: "gre-control", RunOnStart: true})}, nil
}
