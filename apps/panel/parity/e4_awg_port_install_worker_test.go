package parity_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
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

type portObservationRequest struct {
	ctx   context.Context
	c     awgports.PortChallenge
	reply chan []awgports.PortObservation
}

type portInstallLab struct {
	f        productAccessOperator
	client   *river.Client[pgx.Tx]
	requests chan portObservationRequest
	device   uuid.UUID
	mark     int64
}

// The callback has no access to the expected result. The test goroutine
// services both workers using the actual observer sockets in the kernel lab.
func startPortInstaller(t *testing.T, f productAccessOperator, device uuid.UUID) *portInstallLab {
	return startPortInstallerWithPool(t, f, device, f.pool, false)
}

func startPortInstallerWithPool(t *testing.T, f productAccessOperator, device uuid.UUID, work *pgxpool.Pool, wake bool) *portInstallLab {
	s := &portInstallLab{f: f, device: device, requests: make(chan portObservationRequest)}
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	observe := func(ctx context.Context, c awgports.PortChallenge) ([]awgports.PortObservation, error) {
		req := portObservationRequest{ctx, c, make(chan []awgports.PortObservation, 1)}
		select {
		case s.requests <- req:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case out := <-req.reply:
			return out, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if wake {
		// Register the real worker but omit its timer. Only the installer
		// can request an immediate sweep in this isolated River client.
		panelapp.RegisterAWGPortCleanupWorker(f.pool, workers, queues)
	}
	if panelapp.RegisterAWGPortInstallWorker(work, workers, queues, observe) != nil || f.pool.QueryRow(f.ctx, "SELECT coalesce(max(id),0) FROM panel_scheduler.river_job").Scan(&s.mark) != nil {
		t.Fatal("install registration")
	}
	var e error
	s.client, e = river.NewClient(riverpgxv5.New(f.pool), &river.Config{TestOnly: true, Schema: schema.StandSchedulerSchema, Logger: slog.New(slog.DiscardHandler), Workers: workers, Queues: queues})
	if e != nil || s.client.Start(f.ctx) != nil {
		t.Fatal("start port installer")
	}
	return s
}
func (s *portInstallLab) stop(t *testing.T) {
	if s.client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.client.StopAndCancel(ctx) != nil {
		t.Error("stop port installer")
	}
	s.client = nil
}

// Leave the result of PREPARE unapplied. Once the dedicated exit has
// stopped, a fresh River instance must recover the dispatch without ARM,
// a new installation or a fabricated release.
func checkInterruptedInstall(t *testing.T, f productAccessOperator) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 19*time.Second)
	defer cancel()
	var id, installation uuid.UUID
	var watermark int64
	if f.pool.QueryRow(ctx, `SELECT id,installation_id,(SELECT coalesce(max(id),0) FROM panel_scheduler.river_job)
 FROM panel.awg_port_reservations WHERE phase='applying' AND revision=2 AND transport='udp'
 AND NOT EXISTS (SELECT FROM panel.awg_port_cleanup_queue)
 AND (SELECT count(*) FROM panel.awg_port_reservations WHERE phase='applying')=1`).Scan(&id, &installation, &watermark) != nil {
		t.Fatal("interrupted UDP application")
	}
	for {
		var due bool
		if f.pool.QueryRow(ctx, "SELECT updated_at+interval '12 seconds'<=clock_timestamp() FROM panel.awg_port_reservations WHERE id=$1 AND phase='applying' AND revision=2 AND installation_id=$2", id, installation).Scan(&due) != nil {
			t.Fatal("interrupted application missing")
		}
		if due {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("application recovery clock")
		case <-time.After(50 * time.Millisecond):
		}
	}
	pool, e := pgxpool.NewWithConfig(ctx, f.pool.Config())
	if e != nil {
		t.Fatal("application recovery pool")
	}
	defer pool.Close()
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	periodic := panelapp.RegisterAWGPortCleanupWorker(pool, workers, queues)
	client, e := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: schema.StandSchedulerSchema, Logger: slog.New(slog.DiscardHandler), Workers: workers, Queues: queues, PeriodicJobs: []*river.PeriodicJob{periodic}})
	if e != nil || client.Start(ctx) != nil {
		t.Fatal("application recovery start")
	}
	defer func() {
		timeout, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if client.StopAndCancel(timeout) != nil {
			t.Error("application recovery stop")
		}
	}()
	for {
		var ok bool
		if pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM panel.awg_port_reservations r JOIN panel.awg_port_cleanup_queue q ON q.reservation_id=r.id
 WHERE r.id=$1 AND r.installation_id=$2 AND r.phase='withdrawing' AND r.revision=3 AND r.cleanup_id IS NULL
 AND (SELECT count(*) FROM panel.awg_port_reservation_slots WHERE reservation_id=r.id)=2
 AND NOT EXISTS(SELECT FROM panel.awg_port_cleanup_receipts WHERE installation_id=$2)
 AND NOT EXISTS(SELECT FROM panel.awg_port_anchors WHERE installation_id=$2))
 AND NOT EXISTS(SELECT FROM panel_scheduler.river_job WHERE id>$3 AND kind='awg_port_install')
 AND (SELECT count(*) FROM panel_scheduler.river_job WHERE id>$3 AND kind='awg_port_cleanup' AND queue=kind
 AND attempt=1 AND max_attempts=1 AND state='discarded' AND cardinality(errors)=1
 AND errors[1]->>'error'='AWG port cleanup awaiting confirmation')=1`, id, installation, watermark).Scan(&ok) != nil {
			t.Fatal("recovery evidence")
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("application not recovered")
		case <-time.After(25 * time.Millisecond):
		}
	}
	if n, e := awgports.WithdrawAbandoned(ctx, pool); e != nil || n != 0 {
		t.Fatal("interrupted application withdrawn twice")
	}
	writeE4BridgeMarker(t, filepath.Join(os.Getenv("ICESLAB_E4_PORT_BRIDGE"), "recovery.checked"))
}
func (s *portInstallLab) submit(t *testing.T, id uuid.UUID, rollback bool) {
	t.Helper()
	ctx := s.f.ctx
	submit := func(tx pgx.Tx) error { return panelapp.ScheduleAWGPortInstall(ctx, tx, s.client, s.device, id) }
	if rollback {
		tx, e := s.f.pool.Begin(ctx)
		if e != nil {
			t.Fatal("install rollback transaction")
		}
		err := submit(tx)
		if tx.Rollback(ctx) != nil || err != nil {
			t.Fatal("install rollback")
		}
		var count int
		if s.f.pool.QueryRow(ctx, "SELECT count(*) FROM panel_scheduler.river_job WHERE kind='awg_port_install' AND id>$1", s.mark).Scan(&count) != nil || count != 0 {
			t.Fatal("installation survived rollback")
		}
	}
	if e := pgx.BeginTxFunc(ctx, s.f.pool, pgx.TxOptions{}, submit); e != nil {
		t.Fatalf("schedule install %T", e)
	}
}
func (s *portInstallLab) job(t *testing.T, id uuid.UUID, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(s.f.ctx, 4*time.Second)
	defer cancel()
	for {
		var state string
		var exact bool
		if s.f.pool.QueryRow(ctx, `SELECT min(state::text),bool_and(queue=kind AND max_attempts=1 AND
 args=jsonb_build_object('device',$2::text,'reservation',$3::text) AND
 CASE WHEN state='discarded' THEN cardinality(errors)=1 AND errors[1]->>'error'='AWG port installation withdrawn pending cleanup'
 ELSE coalesce(cardinality(errors),0)=0 END AND (state='available' OR attempt=1))
 FROM panel_scheduler.river_job WHERE id>$1 AND kind='awg_port_install' AND args->>'reservation'=$3::text HAVING count(*)=1`, s.mark, s.device.String(), id.String()).Scan(&state, &exact) != nil || !exact {
			t.Fatal("unexpected install job identity or attempt")
		}
		if state == want {
			return
		}
		if state != "available" && state != "running" || ctx.Err() != nil {
			t.Fatalf("install state %s expected %s", state, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func (s *portInstallLab) wait(t *testing.T, dir, proto string, id uuid.UUID) (awgports.Application, func()) {
	t.Helper()
	var req portObservationRequest
	select {
	case req = <-s.requests:
	case <-time.After(4 * time.Second):
		s.job(t, id, "running")
		t.Fatal("missing install observer")
	}
	s.job(t, id, "running")
	var a awgports.Application
	if pgx.BeginTxFunc(s.f.ctx, s.f.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var e error
		a, e = awgports.ReadApplication(s.f.ctx, tx, s.device, id)
		return e
	}) != nil || req.c.Device != s.device || req.c.Reservation != id || req.c.Installation != a.Installation || req.c.Transport != proto || a.Request.Transport != proto {
		t.Fatal("observer identity")
	}
	if n, e := awgports.WithdrawAbandoned(s.f.ctx, s.f.pool); e != nil || n != 0 {
		t.Fatal("premature installation recovery")
	}
	return a, func() {
		obs, e := kernelObserver(t, dir, proto, nil)(req.ctx, req.c)
		if e != nil {
			t.Fatal("scheduled kernel probe")
		}
		req.reply <- obs
		s.job(t, id, "completed")
		if pgx.BeginTxFunc(s.f.ctx, s.f.pool, pgx.TxOptions{}, func(tx pgx.Tx) error { return panelapp.ScheduleAWGPortInstall(s.f.ctx, tx, s.client, s.device, id) }) == nil {
			t.Fatal("active installation scheduled twice")
		}
	}
}
