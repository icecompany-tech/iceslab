package parity_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Share only the fixture authority. The exit has its own relay, identity,
// serving process and delivery acknowledgement, independent of the AWG entry.
func startPairedExit(t *testing.T, f productAccessOperator, x productAccessFixture, pki greR2PKI) string {
	t.Helper()
	if os.Getenv("ICESLAB_E4_AWG_PAIRED") != "1" {
		return ""
	}
	if (os.Getenv("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1") == (os.Getenv("ICESLAB_E4_AWG_AB") == "1") || os.Getenv("ICESLAB_E4_AWG_TUNNEL") != "1" {
		t.Fatal("paired exit requires exactly one supported TUN topology")
	}
	dir := validateE4BridgeDir(t, filepath.Join(filepath.Dir(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR")), "paired"))
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("expected empty paired bridge")
	}
	registerE4PersonalRelay(t, f, x, dir)
	for name, value := range map[string]string{
		"ca.crt": pki.ca.certPEM, "server.crt": pki.agent.certPEM, "server.key": pki.agent.keyPEM, "client.crt": pki.panel.certPEM,
		"binding.id": x.bindingA.String(), "node.id": x.node.String(), "control.id": x.userB.String(),
	} {
		writeE4BridgeFile(t, filepath.Join(dir, name), value)
	}
	writeE4BridgeMarker(t, filepath.Join(dir, "setup"))
	waitE4BridgeMarker(t, filepath.Join(dir, "ready"))
	return dir
}

// Take the ordinary user's command from the subscription fixture, independently
// of the personal-source transport. Only its VLESS credential crosses the bridge.
func pairedControlCommand(t *testing.T, f productAccessOperator, x productAccessFixture) string {
	t.Helper()
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("begin paired control snapshot")
	}
	defer func() { _ = tx.Rollback(f.ctx) }()
	var node uuid.UUID
	if err := tx.QueryRow(f.ctx, "SELECT node_id FROM profile_node_bindings WHERE id=$1", x.bindingB).Scan(&node); err != nil || node == x.node || node == uuid.Nil {
		t.Fatal("invalid control node")
	}
	now := time.Now().UTC()
	target, err := subscribers.DesiredNodeMembership(f.ctx, tx, x.userB, node, now)
	if err != nil || target == nil || target.NodeID != node || target.Action != subscribers.MembershipAdd || target.Add == nil || target.Add.InboundIDs == nil || !slices.Equal(*target.Add.InboundIDs, []string{x.bindingB.String()}) || target.Add.UserID != x.userB.String() || target.Add.Credentials.XrayUUID != x.userB.String() {
		t.Fatal("expected the ordinary binding only")
	}
	private, err := subscribers.DesiredNodeMembership(f.ctx, tx, x.userB, x.node, now)
	if err != nil || (private != nil && (private.Add != nil || private.CascadeAdd != nil)) {
		t.Fatal("control subscriber admitted to private binding")
	}
	add := *target.Add
	add.Credentials = wire.ProtocolCredentials{XrayUUID: x.userB.String()}
	data, err := json.Marshal(add)
	if err != nil {
		t.Fatal("encode paired control")
	}
	return string(data)
}

func checkPairedExit(t *testing.T, f productAccessOperator, dir string, v peerVLESS, agent panelapp.PersonalSourceAgent) func() {
	t.Helper()
	if err := panelapp.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
		t.Fatal("paired VLESS mTLS grant")
	}
	x := v.fixture
	receipt := readE4PersonalReceipt(t, f, x)
	if receipt.Revision <= v.revision || receipt.Pending || receipt.AssignmentID != v.assignment || receipt.BindingID != x.bindingA || receipt.LeaseID.String() != v.lease.ID || receipt.LeaseVersion != int64(v.lease.Version) || receipt.AddressID.String() != v.lease.CandidateID || receipt.XrayUUID != x.userA {
		t.Fatal("paired VLESS receipt mismatch")
	}
	var control string
	if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", x.userB).Scan(&control); err != nil || control == "" || control == v.token {
		t.Fatal("missing second subscriber")
	}
	initialControl := pairedControlCommand(t, f, x)
	var controlURI string
	subscriptions := func(visible bool) string {
		t.Helper()
		raw := awaitRawSubscription(t, f, v.token, func(s string) bool { return vlessWireScope(s, x.userA, "127.0.0.1:444", "127.0.0.1:443", visible) })
		second := strings.TrimSpace(awaitRawSubscription(t, f, control, func(s string) bool { return vlessWireScope(s, x.userB, "127.0.0.1:444", "127.0.0.1:443", false) }))
		if controlURI != "" && (second != controlURI || pairedControlCommand(t, f, x) != initialControl) {
			t.Fatal("control scope changed")
		}
		controlURI = second
		return raw
	}
	uri := assertPublicRawVLESSBody(t, subscriptions(true), x.userA, x.bindingA)
	writeE4BridgeFile(t, filepath.Join(dir, "control.add"), initialControl)
	writeE4BridgeFile(t, filepath.Join(dir, "control.uri"), controlURI)
	writeE4BridgeFile(t, filepath.Join(dir, "client.uri"), uri)
	waitE4BridgeMarker(t, filepath.Join(dir, "connected"))
	return func() {
		t.Helper()
		// The AWG peer has been removed. VLESS must still have the same receipt.
		if current := readE4PersonalReceipt(t, f, x); current != receipt || assertPublicRawVLESSBody(t, subscriptions(true), x.userA, x.bindingA) != uri {
			t.Fatal("AWG removal changed VLESS evidence")
		}
		code, body := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+v.assignment.String()+"/personal-source", map[string]any{"action": "revoke", "expectedVersion": receipt.AssignmentVersion}, f.origin)
		if code != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatal("paired operator withdrawal")
		}
		if err := panelapp.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
			t.Fatal("paired VLESS mTLS withdrawal")
		}
		subscriptions(false)
		writeE4BridgeMarker(t, filepath.Join(dir, "revoked"))
		waitE4BridgeMarker(t, filepath.Join(dir, "done"))
	}
}
