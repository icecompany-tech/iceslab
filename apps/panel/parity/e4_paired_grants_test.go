package parity_test

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// Before opening the traffic probes, exercise the operator boundary with
// real grant rows for both owners and a journaled route for the first.
// The GRE link is simulated. Both agents receive mTLS commands.
func checkPairGrants(t *testing.T, f productAccessOperator, dir string, v *peerVLESS, first, other awgdevices.Device, peer awgdevices.PeerRef, control batchRecoveryAddress, agent panelapp.PersonalSourceAgent, route panelapp.AWGPeerRoute, retire func(func())) {
	t.Helper()
	x := v.fixture
	source := exitrights.AddressAssessment{ID: control.ID.String(), PublicIP: control.PublicIP, State: exitrights.AddressConfirmed}
	otherProduct := uuid.New()
	l := personalProtocolLease(t, f.ctx, exitrights.NewStore(f.pool), productAccessFixture{userA: x.userB, node: x.node}, otherProduct, source, time.Now().UTC(), "amneziawg")
	second := panelapp.AWGPeerRoute{Peer: peer, ProductID: otherProduct, LeaseID: uuid.MustParse(l.ID), LeaseVersion: int64(l.Version)}
	awgGrantAssign(t, f, other, second, 0)
	if err := panelapp.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
		t.Fatal("pre-pause VLESS delivery")
	}
	raw := awaitRawSubscription(t, f, v.token, func(body string) bool { return vlessWireScope(body, x.userA, "127.0.0.1:444", "127.0.0.1:443", true) })
	writeE4BridgeFile(t, filepath.Join(dir, "pause.uri"), assertPublicRawVLESSBody(t, raw, x.userA, x.bindingA))
	waitE4BridgeMarker(t, filepath.Join(dir, "pause.connected"))
	initial := readE4PersonalReceipt(t, f, x)
	if initial.Pending || initial.AssignmentID != v.assignment || initial.LeaseID.String() != v.lease.ID || initial.LeaseVersion != int64(v.lease.Version) {
		t.Fatal("pre-pause receipt")
	}
	step := func(action string, version int64, want int) {
		t.Helper()
		input := map[string]any{"action": action, "expectedVersion": version, "expectedLeaseVersion": v.lease.Version, "expectedAWGLeaseVersion": route.LeaseVersion + version - 2}
		if action == "renewPausedPair" {
			input["extendSeconds"] = 120
		}
		status, body := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+v.assignment.String()+"/personal-source", input, f.origin)
		if status != want || (status == 200 && (mapInt64(body, "version") != version+1 || mapString(body, "status") != "queued")) {
			t.Fatalf("pair stage %s status=%d expected=%d", action, status, want)
		}
		if status == 200 {
			v.lease.Version++
		}
		awgGrantRead(t, f, first, 2, "revoked")
		awgGrantRead(t, f, other, 1, "assigned")
		v.await(t, f, false)
	}
	step("pausePair", 2, 200)
	if err := panelapp.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
		t.Fatal("paired mTLS pause")
	}
	writeE4BridgeMarker(t, filepath.Join(dir, "paused"))
	waitE4BridgeMarker(t, filepath.Join(dir, "paused.checked"))
	step("renewPausedPair", 3, 200)
	step("resumePair", 4, 409)                    // GRE still live despite VLESS withdrawal
	retire(func() { step("resumePair", 4, 409) }) // missing entry receipt despite closed gate
	step("resumePair", 4, 200)
	expectAWGGrantStaleAssign(t, f, first, route, 2)
	awgGrantRead(t, f, other, 1, "assigned")
	awgGrantRevoke(t, f, other, 1)
	v.revision = initial.Revision
	if f.abPanel != nil {
		f.abPanel.arm(t, f, *v, first, other, second)
	}
	writeE4BridgeMarker(t, filepath.Join(dir, "pair-cycle.checked"))
}
