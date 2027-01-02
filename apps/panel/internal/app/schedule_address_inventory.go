package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const addressInventoryQueue = "fleet_address_inventory"

type addressInventoryArgs struct{}

func (addressInventoryArgs) Kind() string { return addressInventoryQueue }

type addressInventoryAgent interface {
	ReadAddressInventory(context.Context, uuid.UUID) (wire.AddressSnapshot, error)
}

type addressInventoryWorker struct {
	river.WorkerDefaults[addressInventoryArgs]
	store *addressinventory.Store
	agent addressInventoryAgent
	clock kernel.Clock
}

func (w *addressInventoryWorker) Work(ctx context.Context, _ *river.Job[addressInventoryArgs]) error {
	nodes, err := w.store.Candidates(ctx)
	if err != nil {
		return fmt.Errorf("list inventory candidates: %w", err)
	}
	return runScheduledItems(ctx, nodes, w.collect)
}

func (w *addressInventoryWorker) collect(ctx context.Context, node uuid.UUID) error {
	ticket, err := w.store.Begin(ctx, node)
	if err != nil {
		return fmt.Errorf("reserve inventory poll: %w", err)
	}
	if ticket == 0 {
		return nil
	}
	poll, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	snapshot, err := w.agent.ReadAddressInventory(poll, node)
	if errors.Is(err, fleet.ErrAgentUnsupported) {
		if err := w.store.MarkUnsupported(ctx, node, ticket); err != nil {
			return fmt.Errorf("record unsupported inventory: %w", err)
		}
		return nil
	}
	if err != nil {
		// A failed poll invalidates cached evidence while leaving node health
		// and compatibility independent.
		var reply *fleet.AgentError
		needsNew := errors.As(err, &reply) && reply.Status == http.StatusServiceUnavailable
		if err := w.store.MarkFailed(ctx, node, ticket, needsNew); err != nil {
			return fmt.Errorf("record inventory poll failure: %w", err)
		}
		return nil
	}
	if _, err := w.store.Save(ctx, node, ticket, snapshot, w.clock.Now()); err != nil {
		return fmt.Errorf("save inventory observation: %w", err)
	}
	return nil
}

func registerAddressInventoryWorker(pool *pgxpool.Pool, workers *river.Workers, queues map[string]river.QueueConfig) *river.PeriodicJob {
	river.AddWorker(workers, &addressInventoryWorker{
		store: addressinventory.New(pool), agent: fleet.NewUserTransport(fleet.NewNodes(pool)), clock: kernel.SystemClock{},
	})
	queues[addressInventoryQueue] = river.QueueConfig{MaxWorkers: 1}
	return river.NewPeriodicJob(river.PeriodicInterval(30*time.Second),
		func() (river.JobArgs, *river.InsertOpts) {
			return addressInventoryArgs{}, &river.InsertOpts{Queue: addressInventoryQueue, MaxAttempts: 1,
				UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{
					rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
					rivertype.JobStateRetryable, rivertype.JobStateScheduled,
				}},
			}
		}, &river.PeriodicJobOpts{ID: addressInventoryQueue, RunOnStart: true})
}
