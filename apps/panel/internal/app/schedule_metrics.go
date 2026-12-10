package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const metricsPollQueue = "scheduler_node_metrics"

type metricPoll struct {
	NodeID uuid.UUID `json:"nodeId"`
}

func (metricPoll) Kind() string { return "scheduled_node_metrics" }

type metricRuntime interface {
	RunNodeMetrics(context.Context, uuid.UUID) error
}
type metricWorker struct {
	river.WorkerDefaults[metricPoll]
	r metricRuntime
}

func (w *metricWorker) Work(ctx context.Context, j *river.Job[metricPoll]) error {
	if j.Args.NodeID == uuid.Nil {
		return fmt.Errorf("refuse metrics job: %w", river.JobCancel(errors.New("missing node ID")))
	}
	if err := w.r.RunNodeMetrics(ctx, j.Args.NodeID); err != nil {
		return fmt.Errorf("read node metrics: %w", err)
	}
	return nil
}
func (r *standScheduleRuntime) enqueueMetrics(ctx context.Context) error {
	targets, err := r.nodes.MetricsTargets(ctx)
	if err != nil {
		return fmt.Errorf("list metrics targets: %w", err)
	}
	if len(targets) == 0 {
		return nil
	}
	client, err := river.ClientFromContextSafely[pgx.Tx](ctx)
	if err != nil {
		return fmt.Errorf("locate metrics queue: %w", err)
	}
	opts := river.InsertOpts{Queue: metricsPollQueue, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled}}}
	jobs := make([]river.InsertManyParams, 0, len(targets))
	for _, n := range targets {
		jobs = append(jobs, river.InsertManyParams{Args: metricPoll{n.ID}, InsertOpts: &opts})
	}
	if _, err = client.InsertMany(ctx, jobs); err != nil {
		return fmt.Errorf("queue metrics targets: %w", err)
	}
	return nil
}
func (r *standScheduleRuntime) RunNodeMetrics(ctx context.Context, id uuid.UUID) error {
	n, ok, err := r.nodes.PollNode(ctx, id)
	if err != nil {
		return fmt.Errorf("read current metrics target: %w", err)
	}
	if !ok || n.Status == "unreachable" {
		return nil
	}
	tr, err := fleet.NewInboundTransport(ctx, r.nodes, id, n.Address)
	if err != nil {
		return fmt.Errorf("prepare metrics transport: %w", err)
	}
	defer tr.CloseIdleConnections()
	v, err := tr.PollMetrics(ctx, id)
	if err != nil {
		return fmt.Errorf("poll host metrics: %w", err)
	}
	if err = fleet.CacheNodeMetrics(ctx, r.redis, id, v); err != nil {
		return fmt.Errorf("cache host metrics: %w", err)
	}
	return nil
}
