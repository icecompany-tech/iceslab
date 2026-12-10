package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const scheduledNodeHealthQueue = "scheduler_node_health"
const scheduledNodeHealthConcurrency = 8

type scheduledNodeHealth struct {
	NodeID uuid.UUID `json:"nodeId"`
}

func (scheduledNodeHealth) Kind() string { return "scheduled_node_health" }

type scheduledNodeHealthRuntime interface {
	RunNodeHealth(context.Context, uuid.UUID) error
}

type nodeHealthWorker struct {
	river.WorkerDefaults[scheduledNodeHealth]
	runtime scheduledNodeHealthRuntime
}

func addScheduledNodeHealthWorker(workers *river.Workers, runtime scheduledNodeHealthRuntime) {
	river.AddWorker(workers, &nodeHealthWorker{runtime: runtime})
}

func (w *nodeHealthWorker) Work(ctx context.Context, job *river.Job[scheduledNodeHealth]) error {
	if job.Args.NodeID == uuid.Nil {
		return fmt.Errorf("refuse health job: %w", river.JobCancel(errors.New("missing node ID")))
	}
	if err := w.runtime.RunNodeHealth(ctx, job.Args.NodeID); err != nil {
		return fmt.Errorf("poll scheduled node: %w", err)
	}
	return nil
}

// The periodic worker only inserts IDs. Each child gets an independent timeout
// and loads its own current node configuration immediately before polling.
func enqueueScheduledNodeHealth(ctx context.Context, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	client, err := river.ClientFromContextSafely[pgx.Tx](ctx)
	if err != nil {
		return fmt.Errorf("locate scheduler for health jobs: %w", err)
	}
	opts := river.InsertOpts{Queue: scheduledNodeHealthQueue, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled}}}
	jobs := make([]river.InsertManyParams, 0, len(ids))
	seen := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		if id == uuid.Nil {
			return errors.New("cannot schedule health for a missing node ID")
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		jobs = append(jobs, river.InsertManyParams{Args: scheduledNodeHealth{NodeID: id}, InsertOpts: &opts})
	}
	// InsertMany commits the whole inventory in one transaction. On a retry, outstanding
	// children (including a running last attempt) retain their place in the queue.
	if _, err = client.InsertMany(ctx, jobs); err != nil {
		return fmt.Errorf("enqueue node health jobs: %w", err)
	}
	return nil
}
