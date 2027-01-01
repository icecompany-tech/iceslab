package parity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	ng "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5/pgxpool"
)

const abInterruptEnv = "ICESLAB_E4_AWG_AB_INTERRUPT"

type abApplyInput struct {
	Route    panelapp.AWGPeerRoute
	Previous ng.Result
	Address  netip.Addr
}

func abApplyExecutable(t *testing.T, root string) string {
	t.Helper()
	exe, err := os.Executable()
	links, linkErr := net.Interfaces()
	real, pathErr := filepath.EvalSymlinks(root)
	if runtime.GOOS != "linux" || err != nil || linkErr != nil || len(links) != 1 || links[0].Flags&net.FlagLoopback == 0 ||
		links[0].Flags&net.FlagUp == 0 || pathErr != nil || root != real || filepath.Base(exe) != "panel.test" ||
		filepath.Join(filepath.Dir(exe), "bridge") != root || validateE4BridgeDir(t, root) != root {
		t.Fatal("isolated A/B apply process required")
	}
	return exe
}

// Run only as a child of the isolated A/B test. Its own database sessions,
// advisory lock and RPC stack disappear together on SIGKILL.
func TestABInterruptedApplyChild(t *testing.T) {
	if os.Getenv("ICESLAB_AB_APPLY_CHILD") != "1" {
		t.Skip("private A/B apply subprocess")
	}
	root := os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR")
	abApplyExecutable(t, root)
	out := os.NewFile(3, "exit-ack")
	if out == nil {
		t.Fatal("missing ACK pipe")
	}
	defer out.Close()
	var in abApplyInput
	if json.NewDecoder(io.LimitReader(os.Stdin, 8192)).Decode(&in) != nil || in.Route.Revision != "2" || in.Previous.Revision != "1" || in.Address.String() != "10.77.0.11" {
		t.Fatal("bad A/B apply input")
	}
	dsn := os.Getenv("ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL")
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_product_access_test" || u.RawQuery != "" || u.User != nil || u.Fragment != "" {
		t.Fatal("bad A/B database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open A/B child pool")
	}
	defer pool.Close()
	r := in.Route
	agents := fleet.NewUserTransport(fleet.NewNodes(pool))
	defer agents.CloseIdleConnections()
	a := &abRouteAgent{root: root, interrupt: true, transport: fleet.NativeGRETransport{Agents: agents},
		peerRouteAgent: &peerRouteAgent{plans: map[uuid.UUID]wire.NativeGREPlan{}, active: map[uuid.UUID]wire.NativeGREPolicy{}, calls: map[uuid.UUID]int{},
			inventory: map[uuid.UUID]wire.NativeGREInventory{r.Entry.NodeID: fixtureGREInventory(r.Entry), r.Exit.NodeID: fixtureGREInventory(r.Exit, in.Address)}}}
	router, err := panelapp.NewAWGPeerRouter(ctx, pool, a, func(_ context.Context, id awgdevices.Identity) (panelapp.AWGPeerRoute, error) {
		if id != r.Peer.Identity {
			return panelapp.AWGPeerRoute{}, ng.ErrStaleRevision
		}
		return r, nil
	})
	if err != nil {
		t.Fatal("open A/B child router")
	}
	defer router.Close()
	// abRouteAgent.Commit calls this only after checking the exact mTLS ACK.
	a.afterExit = func() {
		if len(a.resumed) != 2 || a.resumed[0].Fence.Side != ng.Exit || a.resumed[1].Fence.Side != ng.Entry || json.NewEncoder(out).Encode([2]ng.Fence{a.resumed[1].Fence, a.resumed[0].Fence}) != nil {
			t.Fatal("missed exit ACK")
		}
		<-ctx.Done()
		t.Fatal("parent missed A/B interruption")
	}
	_, _ = router.Apply(ctx, r, in.Previous)
	t.Fatal("unexpected return from interrupted apply")
}

func interruptABApply(t *testing.T, f productAccessOperator, root string, in abApplyInput, router *panelapp.AWGPeerRouter) (ng.Result, [2]ng.Fence) {
	exe := abApplyExecutable(t, root)
	// The scheduler also polls node addresses on startup. Advance the synthetic
	// observation only through the pinned exit handler. Never overwrite
	// a failed inventory in SQL to make a later application succeed.
	var snapshot []byte
	if f.pool.QueryRow(f.ctx, "SELECT snapshot FROM panel.node_address_inventory WHERE node_id=$1 AND NOT failed AND NOT unsupported", in.Route.Exit.NodeID).Scan(&snapshot) != nil || len(snapshot) == 0 {
		t.Fatal("missing initial exit inventory")
	}
	var next wire.AddressSnapshot
	if json.Unmarshal(snapshot, &next) != nil || next.NodeID != in.Route.Exit.NodeID.String() {
		t.Fatal("wrong initial inventory")
	}
	revision, err := strconv.ParseUint(next.Revision, 10, 63)
	if err != nil || revision == 0 {
		t.Fatal("wrong initial inventory revision")
	}
	next.Revision = strconv.FormatUint(revision+1, 10)
	next.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	updated, err := json.Marshal(next)
	if err != nil {
		t.Fatal("encode next exit inventory")
	}
	writeE4BridgeFile(t, filepath.Join(root, "ab-interrupted.inventory"), string(updated))
	leaseState := abLeaseState(t, f, in.Route)
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal("encode A/B command")
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal("open A/B witness")
	}
	defer rd.Close()
	defer wr.Close()
	cmd := exec.CommandContext(f.ctx, exe, "-test.run=^TestABInterruptedApplyChild$", "-test.count=1", "-test.timeout=20s")
	cmd.Env = []string{"ICESLAB_AB_APPLY_CHILD=1", "ICESLAB_E4_AWG_BRIDGE_DIR=" + root,
		"PGUSER=" + os.Getenv("PGUSER"), "PGPASSWORD=" + os.Getenv("PGPASSWORD"),
		"ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL=" + os.Getenv("ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL")}
	cmd.Stdin = bytes.NewReader(data)
	cmd.ExtraFiles = []*os.File{wr}
	if err := cmd.Start(); err != nil {
		t.Fatal("start A/B apply process")
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	_ = wr.Close()
	var fences [2]ng.Fence
	r := in.Route
	if rd.SetReadDeadline(time.Now().Add(12*time.Second)) != nil || json.NewDecoder(io.LimitReader(rd, 4096)).Decode(&fences) != nil {
		t.Fatal("missing interrupted commands")
	}
	ack := fences[1]
	entry := ack
	entry.Side, entry.NodeID, entry.Generation = ng.Entry, r.Entry.NodeID, r.Entry.Generation
	if entry != fences[0] || ack.Side != ng.Exit || ack.NodeID != r.Exit.NodeID || ack.Generation != r.Exit.Generation || ack.LinkID != in.Previous.LinkID ||
		ack.AttemptID != r.AttemptID || ack.Revision != r.Revision || !ack.ValidUntil.Equal(r.ValidUntil) || len(ack.PlanSHA256) != 64 {
		t.Fatal("missing interrupted exit ACK")
	}
	interrupted := ng.Result{LinkID: ack.LinkID, AttemptID: ack.AttemptID, Revision: ack.Revision, PlanSHA256: ack.PlanSHA256, ValidUntil: ack.ValidUntil}
	checkABRouteJournal(t, f, interrupted, ng.Applying, false, false)
	if cmd.Process.Kill() != nil || cmd.Wait() == nil || cmd.ProcessState == nil {
		t.Fatal("apply process survived")
	}
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != os.Kill {
		t.Fatal("wrong apply termination")
	}
	checkABRouteJournal(t, f, interrupted, ng.Applying, false, false)
	if f.abPanel != nil {
		f.abPanel.down(t, f, "applying")
	}
	writeE4BridgeMarker(t, filepath.Join(root, "ab-interrupted.killed"))
	waitE4BridgeMarker(t, filepath.Join(root, "ab-interrupted.probed"))
	if f.abPanel != nil {
		f.abPanel.up(t, f, "applying")
	}
	checkABRouteJournal(t, f, interrupted, ng.Applying, false, false)
	if !bytes.Equal(leaseState, abLeaseState(t, f, r)) {
		t.Fatal("lease changed on interrupted apply")
	}
	recoverABApply(t, f, interrupted, r, next, updated)
	if _, err := router.Apply(f.ctx, r, in.Previous); !errors.Is(err, ng.ErrWithdrawn) {
		t.Fatalf("AB rollback replay error=%t stale=%t unready=%t", err != nil, errors.Is(err, ng.ErrStaleRevision), errors.Is(err, wire.ErrNativeGREUnready))
	}
	checkABRouteJournal(t, f, interrupted, ng.Revoked, true, true)
	writeE4BridgeMarker(t, filepath.Join(root, "ab-interrupted.recovered"))
	waitE4BridgeMarker(t, filepath.Join(root, "ab-interrupted.verified"))
	if !time.Now().Before(r.ValidUntil.Truncate(time.Second)) {
		t.Fatal("rollback reached expiry")
	}
	if !bytes.Equal(leaseState, abLeaseState(t, f, r)) {
		t.Fatal("lease changed on interrupted rollback")
	}
	return interrupted, fences
}

// Compare the isolated fixture's leases, grants, locks and full receipts.
// The snapshot stays in memory and never enters the test log.
func abLeaseState(t *testing.T, f productAccessOperator, r panelapp.AWGPeerRoute) []byte {
	t.Helper()
	var state []byte
	var valid bool
	err := f.pool.QueryRow(f.ctx, `SELECT jsonb_agg(jsonb_build_array(to_jsonb(l),
    (SELECT jsonb_agg(to_jsonb(n) ORDER BY n.node_id) FROM panel.exit_lease_node_locks n WHERE n.lease_id=l.id),
    (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.side) FROM panel.exit_lease_receipts a WHERE a.lease_id=l.id),
    (SELECT jsonb_agg(to_jsonb(c) ORDER BY c.side) FROM panel.exit_lease_cleanups c WHERE c.lease_id=l.id),
    (SELECT jsonb_agg(to_jsonb(g) ORDER BY g.device_id) FROM panel.exit_lease_awg_grants g WHERE g.lease_id=l.id)) ORDER BY l.id),
    count(*) FILTER (WHERE l.id=$1 AND l.version=$2 AND l.state='active'
      AND EXISTS (SELECT FROM panel.exit_lease_node_locks n WHERE n.lease_id=l.id)
      AND (SELECT count(*) FROM panel.exit_lease_receipts a WHERE a.lease_id=l.id)=2
      AND EXISTS (SELECT FROM panel.exit_lease_awg_grants g WHERE g.lease_id=l.id AND g.device_id=$3
       AND NOT g.revoked AND g.version=$4 AND g.owner_id=$5))=1
    FROM panel.exit_leases l`, r.LeaseID, r.LeaseVersion, r.Peer.DeviceID, r.GrantVersion, r.Peer.OwnerID).Scan(&state, &valid)
	if err != nil || !valid || len(state) == 0 {
		t.Fatal("interrupted lease integrity")
	}
	return state
}

func recoverABApply(t *testing.T, f productAccessOperator, got ng.Result, r panelapp.AWGPeerRoute, next wire.AddressSnapshot, updated []byte) {
	proof := func() {
		var stored []byte
		var b ng.AWGBinding
		want := ng.AWGBinding{Revision: r.Revision, OwnerID: r.Peer.OwnerID, DeviceID: r.Peer.DeviceID, ProfileID: r.Peer.ProfileID, BindingID: r.Peer.BindingID, DeviceRevision: r.Peer.DeviceRevision, DeliveryRevision: r.Peer.DeliveryRevision, GrantVersion: r.GrantVersion, PairVersion: r.PairVersion, ProductID: r.ProductID, LeaseID: r.LeaseID, LeaseVersion: r.LeaseVersion}
		if f.pool.QueryRow(f.ctx, "SELECT proof FROM panel.native_gre_awg WHERE link_id=$1 AND revision=2", got.LinkID).Scan(&stored) != nil || json.Unmarshal(stored, &b) != nil || b != want {
			t.Fatal("interrupted assignment mismatch")
		}
	}
	proof()
	var ticket int64
	if f.pool.QueryRow(f.ctx, "SELECT ticket FROM panel.node_address_inventory WHERE node_id=$1", r.Exit.NodeID).Scan(&ticket) != nil {
		t.Fatal("missing exit poll")
	}
	var after int64
	if f.pool.QueryRow(f.ctx, "SELECT COALESCE(max(id),0) FROM panel_scheduler.river_job").Scan(&after) != nil {
		t.Fatal("native recovery watermark")
	}
	var skipped func() int64
	if os.Getenv("ICESLAB_E4_AWG_AB_BUSY") == "1" {
		tx := holdABRecovery(t, f, got)
		held := true
		defer func() {
			if held {
				releaseABRecovery(t, tx)
			}
		}()
		skipped = func() int64 {
			id := checkABBusy(t, f, got, after)
			held = false
			releaseABRecovery(t, tx)
			writeE4BridgeMarker(t, filepath.Join(f.abPanel.root, "ab-interrupted.released"))
			return id
		}
	}
	(ownerSimulator{f: f}).withScheduler(t, func() {
		jobAfter := after
		if skipped != nil {
			jobAfter = skipped()
		}
		ctx, cancel := context.WithTimeout(f.ctx, 12*time.Second)
		defer cancel()
		for {
			var completed, failed, confirmed int
			var reason string
			if f.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state='completed' AND attempt=1 AND attempted_at IS NOT NULL AND finalized_at IS NOT NULL),
   count(*) FILTER (WHERE state IN ('cancelled','retryable','discarded')),
 count(*) FILTER (WHERE state='completed' AND metadata->'output'='{"candidates":1,"busy":0}'::jsonb),
 CASE WHEN bool_or(errors::text ILIKE '%40001%') THEN 'serialization'
 WHEN bool_or(errors::text ILIKE '%40P01%') THEN 'deadlock'
 WHEN bool_or(errors::text ILIKE '%deadline%') THEN 'deadline'
 WHEN bool_or(errors::text ILIKE '%withdraw native GRE entry%') THEN 'entry'
 WHEN bool_or(errors::text ILIKE '%withdraw native GRE exit%') THEN 'exit'
 WHEN bool_or(errors::text ILIKE '%list native GRE%') THEN 'list'
 WHEN bool_or(errors::text ILIKE '%recover native GRE link%') THEN 'link'
 ELSE 'other' END FROM panel_scheduler.river_job
   WHERE id>$1 AND kind='native_gre_recovery' AND queue='native_gre_recovery'`, jobAfter).Scan(&completed, &failed, &confirmed, &reason) != nil {
				t.Fatal("native recovery job failed query")
			}
			if failed != 0 || completed > 1 {
				t.Fatal("native recovery job failed " + reason)
			}
			if completed == 1 {
				if confirmed != 1 {
					t.Fatal("native recovery job failed proof")
				}
				var polled, valid bool
				if f.pool.QueryRow(ctx, `SELECT ticket>$2 AND generation=$3::uuid AND revision=$4::text::numeric AND snapshot=$5::jsonb,
      NOT failed AND NOT unsupported AND NOT needs_new_snapshot FROM panel.node_address_inventory WHERE node_id=$1`, r.Exit.NodeID, ticket, next.Generation, next.Revision, updated).Scan(&polled, &valid) != nil || !valid {
					t.Fatal("interrupted exit inventory invalid")
				}
				var inventoryDone bool
				if f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM panel_scheduler.river_job WHERE id>$1 AND kind='fleet_address_inventory' AND queue='fleet_address_inventory' AND state='completed' AND attempt=1)`, after).Scan(&inventoryDone) != nil {
					t.Fatal("missing inventory job")
				}
				if polled && inventoryDone {
					break
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal("native recovery job timeout")
			case <-time.After(50 * time.Millisecond):
			}
		}
		checkABRouteJournal(t, f, got, ng.Revoked, true, true)
		if skipped != nil {
			writeE4BridgeMarker(t, filepath.Join(f.abPanel.root, "ab-interrupted.scanned"))
		}
	})
	if skipped != nil {
		writeE4BridgeMarker(t, filepath.Join(f.abPanel.root, "ab-interrupted.drained"))
	}
	proof()
	if !time.Now().Before(got.ValidUntil.Truncate(time.Second)) || ng.NewPostgresStore(f.pool).RecoverLink(f.ctx, got.LinkID, time.Now) != nil {
		t.Fatal("late or non-idempotent recovery")
	}
}
