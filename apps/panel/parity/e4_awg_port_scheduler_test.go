package parity_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// The replacement was revoked before pinning. Hold its queue row to
// exercise SKIP LOCKED, then abandon the sole winning claim before RPC.
func checkAbandonedPortClaim(t *testing.T, f productAccessOperator, device, id uuid.UUID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	defer cancel()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal("cleanup lock transaction")
	}
	defer tx.Rollback(context.Background())
	var locked bool
	if tx.QueryRow(ctx, `SELECT next_attempt_at<=clock_timestamp() FROM panel.awg_port_cleanup_queue WHERE reservation_id=$1 FOR UPDATE`, id).Scan(&locked) != nil || !locked {
		t.Fatal("replacement not queued")
	}
	if _, found, e := awgports.ClaimCleanup(ctx, f.pool); e != nil || found {
		t.Fatal("claimed locked withdrawal")
	}
	if tx.Rollback(ctx) != nil {
		t.Fatal("unlock replacement")
	}
	type claim struct {
		target awgports.CleanupTarget
		found  bool
		err    error
	}
	start := make(chan struct{})
	done := make(chan claim, 2)
	for range 2 {
		go func() {
			<-start
			target, found, err := awgports.ClaimCleanup(ctx, f.pool)
			done <- claim{target, found, err}
		}()
	}
	close(start)
	a, b := <-done, <-done
	if !a.found {
		a, b = b, a
	}
	if a.err != nil || b.err != nil || !a.found || b.found || a.target != (awgports.CleanupTarget{DeviceID: device, ReservationID: id, Revision: 3}) {
		t.Fatal("concurrent cleanup claims did not select exactly one withdrawal")
	}
}

// Inspect the normal scheduler process after the device lifecycle. The
// disposable exit has already stopped. Later ticks must retry the same
// abandoned withdrawal without ever clearing its slots.
func observePortRetries(t *testing.T, f productAccessOperator) func() {
	t.Helper()
	if os.Getenv("ICESLAB_E4_PORT_SCHEDULED") == "1" {
		checkInterruptedInstall(t, f)
	}
	var watermark int64
	var id uuid.UUID
	var prior time.Time
	if f.pool.QueryRow(f.ctx, `SELECT reservation_id,next_attempt_at,(SELECT coalesce(max(id),0) FROM panel_scheduler.river_job)
 FROM panel.awg_port_cleanup_queue WHERE (SELECT count(*) FROM panel.awg_port_cleanup_queue)=1`).Scan(&id, &prior, &watermark) != nil {
		t.Fatal("expected one abandoned claim")
	}
	return func() {
		var ok bool
		if f.pool.QueryRow(f.ctx, `SELECT q.next_attempt_at>$2 AND r.phase='withdrawing' AND r.revision=3 AND r.cleanup_id IS NULL
 AND (SELECT count(*) FROM panel.awg_port_reservation_slots WHERE reservation_id=r.id)=2
 AND NOT EXISTS (SELECT FROM panel.awg_port_cleanup_receipts WHERE installation_id=r.installation_id)
 AND (SELECT count(*) FROM panel_scheduler.river_job WHERE id>$3 AND kind='awg_port_cleanup' AND queue=kind
  AND state='discarded' AND attempt=1 AND max_attempts=1 AND cardinality(errors)=1
  AND errors[1]->>'error'='AWG port cleanup awaiting confirmation')>=2
 FROM panel.awg_port_cleanup_queue q JOIN panel.awg_port_reservations r ON r.id=q.reservation_id
 WHERE q.reservation_id=$1`, id, prior, watermark).Scan(&ok) != nil || !ok {
			t.Fatal("missing periodic cleanup retry or lost UDP reservation")
		}
	}
}

// Cancel only the abandoned-installation scan. Already queued withdrawals
// still need to close both real gates before any drain is attempted.
type cancelPortSweep struct{ failed atomic.Int32 }
type portSweepTraceKey struct{}

func (*cancelPortSweep) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.HasPrefix(data.SQL, "-- name: WithdrawAbandonedAWGPorts ") {
		return ctx
	}
	c, cancel := context.WithCancel(context.WithValue(ctx, portSweepTraceKey{}, true))
	cancel()
	return c
}
func (s *cancelPortSweep) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(portSweepTraceKey{}) == true && data.Err != nil {
		s.failed.Add(1)
	}
}

// Start a fresh pool and only the production cleanup queue on every pass.
// Running health and GRE jobs here would race the separate route fixture.
func scheduledPortCleanup(t *testing.T, f productAccessOperator, dir string, udp uuid.UUID, retry bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 12*time.Second)
	defer cancel()
	cfg := f.pool.Config()
	var sweep *cancelPortSweep
	if os.Getenv("ICESLAB_E4_PORT_SCHEDULED") == "1" && !retry {
		sweep = &cancelPortSweep{}
		cfg.ConnConfig.Tracer = sweep
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cleanup worker database")
	}
	defer pool.Close()

	stages := []string{"receipt-tcp", "receipt-pending"}
	state := "discarded"
	if retry {
		stages = []string{"receipt-udp"}
		state = "completed"
		// Use the DB clock instead of moving the retry forward in the fixture.
		for {
			var due bool
			if pool.QueryRow(ctx, "SELECT next_attempt_at <= clock_timestamp() FROM panel.awg_port_cleanup_queue WHERE reservation_id=$1", udp).Scan(&due) != nil {
				t.Fatal("lost UDP retry")
			}
			if due {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("UDP retry deadline")
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	if os.Getenv("ICESLAB_E4_PORT_WITHDRAW") == "1" {
		stages = []string{"close-tcp", "close-udp"}
		if retry {
			stages = []string{"drain-tcp", "receipt-tcp", "drain-udp", "receipt-udp"}
		}
	}
	observePortCleanupJob(t, ctx, pool, dir, stages, state, nil)
	if sweep != nil && sweep.failed.Load() != 1 {
		t.Fatal("missing isolated recovery scan failure")
	}
}

func scheduledOutageCleanup(t *testing.T, f productAccessOperator, dir, stage string, id, installation uuid.UUID, before int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 6*time.Second)
	defer cancel()
	pool, e := pgxpool.NewWithConfig(ctx, f.pool.Config())
	if e != nil {
		t.Fatal("outage cleanup pool")
	}
	defer pool.Close()
	// Both RPC responses are held by the exit while this check runs.
	// Neither closing the kernel gate nor receiving a request is a receipt.
	pending := func() {
		t.Helper()
		var retained bool
		if pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM panel.awg_port_reservations r
 JOIN panel.awg_port_cleanup_queue q ON q.reservation_id=r.id
 WHERE r.id=$1 AND r.installation_id=$2 AND r.phase='withdrawing' AND r.revision=3 AND r.cleanup_id IS NULL
 AND (SELECT count(*) FROM panel.awg_port_reservation_slots WHERE reservation_id=$1)=2
 AND NOT EXISTS(SELECT FROM panel.awg_port_cleanup_receipts WHERE installation_id=$2))`, id, installation).Scan(&retained) != nil || !retained {
			t.Fatal("early outage release")
		}
	}
	stages := []string{stage + ".withdraw", stage + ".receipt"}
	if before > 0 {
		// No second client, manual enqueue or startup tick in this case.
		verifyPortCleanupJob(t, ctx, pool, dir, append([]string{stage + ".dispatch"}, stages...), "completed", pending, before)
	} else {
		observePortCleanupJob(t, ctx, pool, dir, stages, "completed", pending)
	}
	var released bool
	if pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM panel.awg_port_reservations r
 JOIN panel.awg_port_cleanup_receipts c ON c.installation_id=r.installation_id AND c.cleanup_id=r.cleanup_id
 JOIN panel.awg_port_anchors a ON a.installation_id=c.installation_id AND a.intent=c.intent
 WHERE r.id=$1 AND r.installation_id=$2 AND r.phase='released' AND r.revision=4 AND c.withdrawal=3
 AND NOT EXISTS(SELECT FROM panel.awg_port_cleanup_queue WHERE reservation_id=$1)
 AND NOT EXISTS(SELECT FROM panel.awg_port_reservation_slots WHERE reservation_id=$1))`, id, installation).Scan(&released) != nil || !released {
		t.Fatal("outage cleanup not committed")
	}
}

func observePortCleanupJob(t *testing.T, ctx context.Context, pool *pgxpool.Pool, dir string, stages []string, state string, pending func()) {
	t.Helper()
	var watermark int64
	if pool.QueryRow(ctx, "SELECT coalesce(max(id),0) FROM panel_scheduler.river_job").Scan(&watermark) != nil {
		t.Fatal("cleanup job watermark")
	}
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	periodic := panelapp.RegisterAWGPortCleanupWorker(pool, workers, queues)
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		// A single isolated leader needs no random maintenance startup delay.
		// Keep the production periodic schedule and its RunOnStart behavior.
		TestOnly: true, Schema: schema.StandSchedulerSchema, Logger: slog.New(slog.DiscardHandler),
		Workers: workers, Queues: queues, PeriodicJobs: []*river.PeriodicJob{periodic},
	})
	if err != nil || client.Start(ctx) != nil {
		t.Fatal("start port cleanup scheduler")
	}
	defer func() {
		drain, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if client.StopAndCancel(drain) != nil {
			t.Error("stop port cleanup scheduler")
		}
	}()
	verifyPortCleanupJob(t, ctx, pool, dir, stages, state, pending, watermark)
}

func verifyPortCleanupJob(t *testing.T, ctx context.Context, pool *pgxpool.Pool, dir string, stages []string, state string, pending func(), watermark int64) {
	t.Helper()
	var job int64
	for _, stage := range stages {
		for {
			file, e := os.Lstat(filepath.Join(dir, stage))
			if e == nil && file.Mode() == 0600 && file.Size() == 0 {
				break
			}
			if !os.IsNotExist(e) || ctx.Err() != nil {
				t.Fatalf("missing job step %s", stage)
			}
			time.Sleep(10 * time.Millisecond)
		}
		// The real kernel reply is still held by the mTLS handler here.
		var running int64
		if pool.QueryRow(ctx, `SELECT coalesce(max(id),0) FROM panel_scheduler.river_job
   WHERE id>$1 AND kind='awg_port_cleanup' AND queue=kind AND state='running' AND attempt=1 AND max_attempts=1 AND args='{}'::jsonb
   HAVING count(*)=1`, watermark).Scan(&running) != nil || running <= watermark || job != 0 && job != running {
			t.Fatal("receipt outside cleanup job")
		}
		job = running
		if pending != nil {
			pending()
		}
		writeE4BridgeMarker(t, filepath.Join(dir, stage+".checked"))
	}
	for {
		var actual string
		var exact bool
		err := pool.QueryRow(ctx, `SELECT state::text,
   CASE WHEN state='discarded' THEN cardinality(errors)=1 AND errors[1]->>'error'='AWG port cleanup awaiting confirmation'
        ELSE coalesce(cardinality(errors),0)=0 END
   FROM panel_scheduler.river_job WHERE id=$1 AND kind='awg_port_cleanup'`, job).Scan(&actual, &exact)
		if err != nil || (actual != "running" && (actual != state || !exact)) {
			t.Fatal("unexpected cleanup job outcome")
		}
		if actual == state {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("cleanup job finalization timeout")
		case <-time.After(25 * time.Millisecond):
		}
	}
	var count int
	if pool.QueryRow(ctx, `SELECT count(*) FROM panel_scheduler.river_job WHERE id>$1 AND kind='awg_port_cleanup'`, watermark).Scan(&count) != nil || count != 1 {
		t.Fatal("extra cleanup job")
	}
}
