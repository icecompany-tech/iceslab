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
	nativeGRERecoveryQueue    = "native_gre_recovery"
	nativeGRERecoveryInterval = 10 * time.Second
	nativeGRERecoveryBudget   = 30 * time.Second
	nativeGRELinkBudget       = 13 * time.Second
	nativeGREBatchSize        = 4
)

type nativeGRERecoveryArgs struct{}

func (nativeGRERecoveryArgs) Kind() string { return nativeGRERecoveryQueue }

type nativeGRERecoveryStore interface {
	RecoveryBatch(context.Context, time.Time, nativegre.RecoveryCandidate, int32) ([]nativegre.RecoveryCandidate, error)
	RecoverLink(context.Context, uuid.UUID, func() time.Time) error
}

type nativeGRERecoveryWorker struct {
	river.WorkerDefaults[nativeGRERecoveryArgs]
	store  nativeGRERecoveryStore
	now    func() time.Time
	cursor nativegre.RecoveryCandidate
}

func registerNativeGRERecoveryWorker(pool *pgxpool.Pool, workers *river.Workers, queues map[string]river.QueueConfig) *river.PeriodicJob {
	river.AddWorker(workers, &nativeGRERecoveryWorker{store: nativegre.NewPostgresStore(pool), now: time.Now})
	queues[nativeGRERecoveryQueue] = river.QueueConfig{MaxWorkers: 1}
	return river.NewPeriodicJob(river.PeriodicInterval(nativeGRERecoveryInterval),
		func() (river.JobArgs, *river.InsertOpts) {
			return nativeGRERecoveryArgs{}, &river.InsertOpts{Queue: nativeGRERecoveryQueue, MaxAttempts: 1,
				UniqueOpts: river.UniqueOpts{ByQueue: true, ByState: []rivertype.JobState{
					rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
					rivertype.JobStateRetryable, rivertype.JobStateScheduled,
				}},
			}
		}, &river.PeriodicJobOpts{ID: nativeGRERecoveryQueue, RunOnStart: true})
}

// Counts describe the scan only. The journal and both agent receipts
// remain authoritative for the outcome of an individual withdrawal.
type nativeGRERecoveryScan struct {
	Candidates int `json:"candidates"`
	Busy       int `json:"busy"`
}

func (w *nativeGRERecoveryWorker) Work(ctx context.Context, _ *river.Job[nativeGRERecoveryArgs]) error {
	var scan nativeGRERecoveryScan
	if err := w.recoverPage(ctx, &scan); err != nil {
		return err
	}
	if err := river.RecordOutput(ctx, scan); err != nil {
		return fmt.Errorf("record native GRE recovery scan: %w", err)
	}
	return nil
}

func (w *nativeGRERecoveryWorker) recoverPage(ctx context.Context, scan *nativeGRERecoveryScan) error {
	ctx, cancel := context.WithTimeout(ctx, nativeGRERecoveryBudget)
	defer cancel()
	listCtx, stopList := context.WithTimeout(ctx, time.Second)
	page, err := w.store.RecoveryBatch(listCtx, w.now().UTC(), w.cursor, nativeGREBatchSize)
	stopList()
	if err != nil {
		return fmt.Errorf("list native GRE recovery work: %w", err)
	}
	*scan = nativeGRERecoveryScan{Candidates: len(page)}
	var failures []error
	for ordinal, candidate := range page {
		if err := ctx.Err(); err != nil {
			return errors.Join(errors.Join(failures...), fmt.Errorf("native GRE recovery interrupted: %w", err))
		}
		linkCtx, stopLink := context.WithTimeout(ctx, nativeGRELinkBudget)
		err := w.store.RecoverLink(linkCtx, candidate.LinkID, w.now)
		stopLink()
		w.cursor = candidate
		if errors.Is(err, nativegre.ErrLinkBusy) {
			scan.Busy++
		} else if err != nil {
			failures = append(failures, fmt.Errorf("native GRE recovery candidate %d: %w", ordinal+1, err))
		}
	}
	// Cycle through the journal even if its oldest rows stay unreachable.
	// The cursor is only a fairness hint. The durable pending rows survive it.
	if len(page) < nativeGREBatchSize {
		w.cursor = nativegre.RecoveryCandidate{}
	}
	return errors.Join(failures...)
}
