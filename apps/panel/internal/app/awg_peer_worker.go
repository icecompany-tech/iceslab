package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
)

const (
	awgPeerQueue     = "awg_peer_withdrawal"
	awgPeerBatchSize = 32
	awgPeerBudget    = 15 * time.Second
)

var errAWGSweep = errors.New("AWG route verification incomplete")

type awgPeerSweepStore interface {
	ListActiveAWG(context.Context, uuid.UUID, int32) ([]uuid.UUID, error)
	CheckActiveAWG(context.Context, uuid.UUID) error
}

type awgPeerSweep struct {
	after uuid.UUID
	store awgPeerSweepStore
}

// The cursor is only a fairness hint. The database is authoritative after
// restart. An unreachable agent must not starve the remainder of the page.
func (s *awgPeerSweep) run(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, awgPeerBudget)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("AWG sweep interrupted: %w", err)
	}
	ids, err := s.store.ListActiveAWG(ctx, s.after, awgPeerBatchSize)
	if err != nil {
		return errAWGSweep
	}
	var failure error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("AWG sweep interrupted: %w", err)
		}
		linkCtx, stop := context.WithTimeout(ctx, nativeGRELinkBudget)
		err := s.store.CheckActiveAWG(linkCtx, id)
		stop()
		s.after = id
		if err != nil && !errors.Is(err, nativegre.ErrLinkBusy) {
			failure = errAWGSweep
		}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("AWG sweep interrupted: %w", err)
	}
	if len(ids) < awgPeerBatchSize {
		s.after = uuid.Nil
	}
	return failure
}

// ReconcileAWGPeerRoutes runs one bounded page with the supplied transport.
// The periodic worker retains its cursor and uses registered mTLS endpoints.
func ReconcileAWGPeerRoutes(ctx context.Context, pool *pgxpool.Pool, agent nativegre.InventoryTransport) error {
	if pool == nil || agent == nil {
		return errAWGSweep
	}
	s := awgPeerSweep{store: nativegre.AWGGuard{PostgresStore: nativegre.NewPostgresStore(pool), Check: keepAWGPeer, Agent: agent}}
	return s.run(ctx)
}

type awgPeerArgs struct{}

func (awgPeerArgs) Kind() string { return awgPeerQueue }

type awgPeerWorker struct {
	river.WorkerDefaults[awgPeerArgs]
	sweep awgPeerSweep
}

func (w *awgPeerWorker) Work(ctx context.Context, _ *river.Job[awgPeerArgs]) error {
	return w.sweep.run(ctx)
}

func registerAWGPeerWorker(pool *pgxpool.Pool, workers *river.Workers, queues map[string]river.QueueConfig) *river.PeriodicJob {
	guard := nativegre.AWGGuard{PostgresStore: nativegre.NewPostgresStore(pool), Check: keepAWGPeer}
	river.AddWorker(workers, &awgPeerWorker{sweep: awgPeerSweep{store: guard}})
	queues[awgPeerQueue] = river.QueueConfig{MaxWorkers: 1}
	return river.NewPeriodicJob(river.PeriodicInterval(5*time.Second), func() (river.JobArgs, *river.InsertOpts) {
		return awgPeerArgs{}, &river.InsertOpts{Queue: awgPeerQueue, MaxAttempts: 1,
			UniqueOpts: river.UniqueOpts{ByQueue: true, ByState: []rivertype.JobState{
				rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
				rivertype.JobStateRetryable, rivertype.JobStateScheduled,
			}}}
	}, &river.PeriodicJobOpts{ID: awgPeerQueue, RunOnStart: true})
}
