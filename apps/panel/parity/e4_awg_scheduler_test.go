package parity_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/awgowner"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	subs "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/jackc/pgx/v5"
)

// The scheduler also owns unrelated periodic tasks. Even when invoked
// outside the runner, never start it on a host with a non-loopback link.
func (s ownerSimulator) withScheduler(t *testing.T, run func()) {
	t.Helper()
	links, err := net.Interfaces()
	if err != nil || len(links) != 1 || links[0].Flags&net.FlagLoopback == 0 || links[0].Flags&net.FlagUp == 0 {
		t.Fatal("AWG scheduler requires an isolated loopback namespace")
	}
	exe, err := os.Executable()
	if err != nil || filepath.Base(exe) != "panel.test" {
		t.Fatal("expected private panel test executable")
	}
	cmd := exec.CommandContext(s.f.ctx, filepath.Join(filepath.Dir(exe), "iceslab"), "worker", "scheduler")
	cmd.Env = []string{
		"PGUSER=" + os.Getenv("PGUSER"), "PGPASSWORD=" + os.Getenv("PGPASSWORD"),
		"ICESLAB_STAND_DATABASE_URL=" + os.Getenv("ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL"),
		"ICESLAB_STAND_REDIS_URL=" + s.f.redisURL,
	}
	if err := cmd.Start(); err != nil {
		t.Fatal("start isolated scheduler")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-done:
			if err != nil {
				t.Error("scheduler stopped unsuccessfully")
			}
		case <-time.After(18 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("scheduler did not drain")
		}
	}()
	run()
}

type awgDeliveryReceipt struct {
	revision                  int64
	phase, digest, coreReport string
	confirmed                 []uuid.UUID
	idle                      bool
}

func (s ownerSimulator) receipt(t *testing.T) awgDeliveryReceipt {
	t.Helper()
	var r awgDeliveryReceipt
	err := s.f.pool.QueryRow(s.f.ctx, `SELECT revision,phase,binding_digest,confirmed_devices,
  applying_device IS NULL AND NOT reduction_requested,
  COALESCE((SELECT (cores->'cores')::text FROM nodes WHERE id=$3),'')
  FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2 AND node_id=$3 AND profile_id=$4`,
		s.endpoint.Target.BindingID, s.ownerID, s.endpoint.Target.NodeID, s.endpoint.ProfileID).
		Scan(&r.revision, &r.phase, &r.digest, &r.confirmed, &r.idle, &r.coreReport)
	if err != nil {
		t.Fatal("read scheduler receipt")
	}
	return r
}

func (s ownerSimulator) assertDevice(t *testing.T, device awgdevices.Device, revoked bool) {
	t.Helper()
	revision := device.Revision
	if revoked {
		revision++
	}
	var ok bool
	err := s.f.pool.QueryRow(s.f.ctx, `SELECT EXISTS(SELECT 1 FROM panel.awg_devices
 WHERE device_id=$1 AND owner_id=$2 AND profile_id=$3 AND revision=$4 AND revoked=$5 AND public_key=$6 AND peer_ip=$7::inet)`,
		device.DeviceID, s.ownerID, s.endpoint.ProfileID, revision, revoked, device.PublicKey, device.PeerIP.String()).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("unexpected durable device state")
	}
}

func (s ownerSimulator) postWithdrawal(t *testing.T, p ownerProcess, v awgdevices.Device) time.Time {
	t.Helper()
	queued, body, start := s.approve(t, p, v, awgowner.Revoke)
	if queued.DeliveryRevision != 0 {
		t.Fatal("queued removal claimed a receipt")
	}
	var recorded bool
	err := s.f.pool.QueryRow(s.f.ctx, "SELECT EXISTS(SELECT 1 FROM panel.awg_owner_issues WHERE operation_id=$1)", body["operationId"]).Scan(&recorded)
	if err != nil || !recorded {
		t.Fatal("withdrawal operation was not recorded")
	}
	s.assertDevice(t, v, true)
	p.post(t, "/v1/awg/revoke", body, 409)
	p.post(t, "/v1/awg/issue", s.request(v), 409)
	return start
}

// Match the delivery itself, not the next job ID. A tick can finish
// without any work between reading a receipt and committing a revoke.
func (s ownerSimulator) removalJob(t *testing.T, ctx context.Context, revision, after int64) int64 {
	t.Helper()
	var job, count, failures int64
	err := s.f.pool.QueryRow(ctx, `SELECT COALESCE(max(j.id) FILTER(WHERE d.revision IS NOT NULL),0),
               count(d.revision),count(*) FILTER(WHERE j.state IN ('discarded','cancelled','retryable'))
        FROM panel_scheduler.river_job j
        LEFT JOIN panel.awg_deliveries d ON j.state='completed'
        AND d.binding_id=$2 AND d.owner_id=$3 AND d.revision=$4
        AND d.phase IN ('active','withdrawn')
        AND d.touched_at BETWEEN j.attempted_at AND j.finalized_at
        WHERE j.kind='awg_devices_reconcile' AND j.id>$1`,
		after, s.endpoint.Target.BindingID, s.ownerID, revision).Scan(&job, &count, &failures)
	if err != nil || count > 1 || failures != 0 {
		t.Fatal("invalid or failed scheduler job")
	}
	return job
}

// The startup budget is shorter than the 20s periodic interval.

func (s ownerSimulator) awaitRemoval(t *testing.T, prior awgDeliveryReceipt, keep uuid.UUID, after int64) (awgDeliveryReceipt, int64) {
	t.Helper()
	limit := 42 * time.Second
	if after == 0 {
		limit = 18 * time.Second
	}
	ctx, cancel := context.WithTimeout(s.f.ctx, limit)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("timed out waiting for scheduled AWG withdrawal")
		case <-tick.C:
			job := s.removalJob(t, ctx, prior.revision+1, after)
			if job == 0 {
				continue
			}
			r := s.receipt(t)
			if !r.idle || r.revision != prior.revision+1 {
				t.Fatal("unexpected scheduler receipt revision")
			}
			if keep != uuid.Nil {
				if r.phase != "active" || r.digest != prior.digest || len(r.confirmed) != 1 || r.confirmed[0] != keep {
					s.reportNeighborFailure(t, r, prior, keep)
				}
			} else if r.phase != "withdrawn" || r.digest != "" || len(r.confirmed) != 0 {
				t.Fatal("final scheduled withdrawal not confirmed")
			}
			return r, job
		}
	}
}

func (s ownerSimulator) verifyScheduledRemoval(t *testing.T, p ownerProcess, a, b awgdevices.Device, revision int64, check func(string, ...awgdevices.Device)) {
	t.Helper()
	before := s.receipt(t)
	if before.revision != revision || before.phase != "active" || !before.idle || before.digest == "" || len(before.confirmed) != 2 ||
		a.DeviceID == b.DeviceID || !slices.Contains(before.confirmed, a.DeviceID) || !slices.Contains(before.confirmed, b.DeviceID) {
		t.Fatal("pair missing before scheduled withdrawal")
	}
	s.assertDevice(t, a, false)
	s.assertDevice(t, b, false)
	start := s.postWithdrawal(t, p, a)
	pending := s.receipt(t)
	if pending.revision != revision || pending.phase != "active" || pending.digest != before.digest || !slices.Equal(pending.confirmed, before.confirmed) {
		t.Fatal("202 is not a confirmed removal")
	}
	s.withScheduler(t, func() {
		reduced, job := s.awaitRemoval(t, before, b.DeviceID, 0)
		s.assertDevice(t, b, false)
		check("service-preserved", b)
		cold := time.Since(start)
		next := s.postWithdrawal(t, p, b)
		final, lastJob := s.awaitRemoval(t, reduced, uuid.Nil, job)
		// Include the earlier completed job in the search. It must never
		// win or invalidate the match for the second acknowledgement.
		if lastJob <= job || s.removalJob(t, s.f.ctx, final.revision, 0) != lastJob {
			t.Fatal("unrelated job changed the final receipt match")
		}
		check("service-empty")
		warm := time.Since(next)
		elapsed, err := json.Marshal([]int64{cold.Milliseconds(), warm.Milliseconds()})
		if err != nil || cold <= 0 || warm <= 0 {
			t.Fatal("invalid withdrawal timings")
		}
		writeE4BridgeFile(t, filepath.Join(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR"), "withdrawal-ms.json"), string(elapsed))
	})
}

// Emit only booleans. The scheduler may have observed different eligibility,
// so these details describe the diagnostic snapshot after the job completed.
func (s ownerSimulator) reportNeighborFailure(t *testing.T, r, prior awgDeliveryReceipt, keep uuid.UUID) {
	t.Helper()
	var access, core, live, configured, device bool
	err := pgx.BeginTxFunc(s.f.ctx, s.f.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		node := s.endpoint.Target.NodeID
		access = subs.CheckAWGDeviceAccess(s.f.ctx, tx, s.ownerID, s.endpoint.ProfileID, s.endpoint.Target.BindingID, node) == nil
		core = !s.endpoint.Generation3 || fleet.CheckAWG3DeviceCore(s.f.ctx, tx, node) == nil
		return tx.QueryRow(s.f.ctx, `SELECT status IN ('online','degraded'), last_inbound_sync_at IS NOT NULL,
            EXISTS (SELECT 1 FROM panel.awg_devices WHERE device_id=$2 AND NOT revoked)
            FROM nodes WHERE id=$1`, node, keep).Scan(&live, &configured, &device)
	})
	t.Fatalf("neighbor missing after scheduled withdrawal snapshot=%t active=%t digest=%t access=%t core=%t live=%t configured=%t same_report=%t device=%t", err == nil, r.phase == "active", r.digest == prior.digest, access, core, live, configured, prior.coreReport == r.coreReport, device)
}

// Exercise the real health writer before the first scheduler job. A periodic
// poll at :00 or :30 must not make this scenario depend on wall-clock phase.
func (s ownerSimulator) checkSchedulerHealth(t *testing.T, installed bool) {
	t.Helper()
	if !s.endpoint.Generation3 {
		return
	}
	ctx := s.f.ctx
	id := s.endpoint.Target.NodeID
	node, ok, err := fleet.NewNodes(s.f.pool).PollNode(ctx, id)
	if err != nil || !ok {
		t.Fatal("missing scheduler health target")
	}
	report, err := s.agent.transport.PollHealth(ctx, id)
	if err != nil || len(report.Cores) != 1 || report.Cores[0].Installed == nil || *report.Cores[0].Installed != installed {
		t.Fatal("unexpected scheduler health report")
	}
	tx, err := s.f.pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin scheduler health check")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	updated, err := fleet.RecordPollHealth(ctx, tx, node, &report, nil, time.Now().UTC().Truncate(time.Millisecond))
	if err != nil || !updated {
		t.Fatal("scheduler health write failed")
	}
	gate := fleet.CheckAWG3DeviceCore(ctx, tx, id)
	if !installed {
		var refusal *fleet.CoreGateError
		if !errors.As(gate, &refusal) {
			t.Fatal("missing module passed generation gate")
		}
		// Roll back the negative control without exposing a false approval.
		return
	}
	if gate != nil || tx.Commit(ctx) != nil {
		t.Fatal("synthetic installed module refused")
	}
}
