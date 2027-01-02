package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

const portInstallQueue = "awg_port_install"

type portInstallArgs struct {
	Device      uuid.UUID `json:"device"`
	Reservation uuid.UUID `json:"reservation"`
}

func (portInstallArgs) Kind() string { return portInstallQueue }
func (portInstallArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: portInstallQueue, MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByQueue: true}}
}

// ScheduleAWGPortInstall is an explicit decision for a single reservation.
// An ordinary reservation never opts in. Do not put plans, addresses, client
// material or callback URLs in River. Recheck the authority again on pickup.
func ScheduleAWGPortInstall(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], device, id uuid.UUID) error {
	if client == nil || tx == nil || device == uuid.Nil || id == uuid.Nil {
		return awgports.ErrChanged
	}
	if ok, err := productaccess.TryLock(ctx, tx); err != nil || !ok {
		return awgports.ErrChanged
	}
	if _, _, err := ResolveAWGPortPreparation(ctx, tx, device, id, 1); err != nil {
		return err
	}
	result, err := client.InsertTx(ctx, tx, portInstallArgs{Device: device, Reservation: id}, nil)
	if err != nil || result == nil || result.UniqueSkippedAsDuplicate {
		return awgports.ErrChanged
	}
	return nil
}

type portInstallWorker struct {
	river.WorkerDefaults[portInstallArgs]
	pool     *pgxpool.Pool
	observe  awgports.Observer
	withdraw bool
}

func (*portInstallWorker) Timeout(*river.Job[portInstallArgs]) time.Duration { return 10 * time.Second }

func (w *portInstallWorker) Work(ctx context.Context, j *river.Job[portInstallArgs]) error {
	if w.pool == nil || w.observe == nil || j == nil || j.JobRow == nil || j.Attempt != 1 || j.MaxAttempts != 1 || j.Queue != portInstallQueue || j.Args.Device == uuid.Nil || j.Args.Reservation == uuid.Nil {
		return errors.New("invalid AWG port installation")
	}
	device, id := j.Args.Device, j.Args.Reservation
	var p awgports.Publication
	opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	// The winner of v1 -> v2 owns this attempt. On an ambiguous commit a
	// later sweep handles v2. A losing worker must never withdraw the winner.
	if err := pgx.BeginTxFunc(ctx, w.pool, opts, func(tx pgx.Tx) error {
		if ok, err := productaccess.TryLock(ctx, tx); err != nil || !ok {
			return awgports.ErrChanged
		}
		var e error
		p, e = BeginAWGPortApplication(ctx, tx, device, id, 1)
		return e
	}); err != nil {
		return errors.New("AWG port dispatch unconfirmed")
	}
	prepared, err := PrepareAWGPortInstall(ctx, w.pool, p)
	attempted := false
	if err == nil {
		attempted, err = prepared.arm(ctx, w.pool)
	}
	if err == nil {
		got, e := ConfirmAWGPortActivation(ctx, w.pool, device, id, w.observe)
		if e == nil && got == (awgports.Status{Version: 3, Status: "active"}) {
			return nil
		}
	}
	// Even after cancellation, try a short fail-closed transition. The CAS
	// cannot undo a confirmed activation whose commit reply was lost.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if e := pgx.BeginTxFunc(cleanup, w.pool, opts, func(tx pgx.Tx) error {
		status, e := awgports.Withdraw(cleanup, tx, device, id, 2)
		if e != nil || status != (awgports.Status{Version: 3, Status: "withdrawing"}) {
			return awgports.ErrChanged
		}
		return nil
	}); e != nil {
		return errors.New("AWG port installation requires readback")
	}
	if w.withdraw && attempted {
		// Keep the durable cleanup job and slots regardless of the RPC result.
		command, stop := context.WithTimeout(context.WithoutCancel(ctx), portCommandBudget)
		retry := prepared.closeUnconfirmed(command, w.pool)
		stop()
		if retry {
			wakePortCleanup(ctx)
		}
	}
	return errors.New("AWG port installation withdrawn pending cleanup")
}

// Ask the existing cleanup worker for one early pass. Use the same unique
// job as the periodic scheduler, without copying any installation material.
// The withdrawal is already committed. An unavailable worker, duplicate
// job or failed enqueue must leave the periodic recovery path intact.
func wakePortCleanup(ctx context.Context) {
	client, err := river.ClientFromContextSafely[pgx.Tx](ctx)
	if err != nil {
		return
	}
	wake, stop := context.WithTimeout(context.WithoutCancel(ctx), 300*time.Millisecond)
	defer stop()
	args, opts := portCleanupJob()
	_, _ = client.Insert(wake, args, opts)
}

// RegisterAWGPortInstallWorker requires a trusted observer supplied by the
// service. Registration is independent of the default receipt-only worker.
func RegisterAWGPortInstallWorker(pool *pgxpool.Pool, workers *river.Workers, queues map[string]river.QueueConfig, observe awgports.Observer) error {
	if pool == nil || workers == nil || queues == nil || observe == nil {
		return awgports.ErrChanged
	}
	if _, exists := queues[portInstallQueue]; exists {
		return awgports.ErrChanged
	}
	if e := river.AddWorkerSafely(workers, &portInstallWorker{pool: pool, observe: observe, withdraw: os.Getenv("ICESLAB_AWG_PORT_WITHDRAW") == "1"}); e != nil {
		return fmt.Errorf("register AWG port install worker: %w", e)
	}
	queues[portInstallQueue] = river.QueueConfig{MaxWorkers: 2}
	return nil
}
