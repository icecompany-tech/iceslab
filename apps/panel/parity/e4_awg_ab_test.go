package parity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

// Two owners share one binding. Only the buyer has a personal exit. The
// ordinary user's packets take the lab's default SNAT on the sink network.
func checkABOwners(t *testing.T, x productAccessFixture, root, serverKey string, first ownerSimulator, pki greR2PKI, check func(string, ...awgdevices.Device)) {
	t.Helper()
	if os.Getenv("ICESLAB_E4_AWG_PAIRED") != "1" || os.Getenv("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1" || first.endpoint.Generation3 {
		t.Fatal("require one paired 1.x input")
	}
	f, agent, target, profile := first.f, first.agent, first.endpoint.Target, first.endpoint.ProfileID
	exitNode := uuid.New()
	f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'fixture-ab-exit','192.0.2.92:3333','online',decode(repeat('01',32),'hex'),now())", exitNode)
	x.node = exitNode
	dir := startPairedExit(t, f, x, pki)
	addresses := seedBatchRecoveryInventory(t, f, exitNode)
	address := addresses[0]
	product := uuid.New()
	source := exitrights.AddressAssessment{ID: address.ID.String(), PublicIP: address.PublicIP, State: exitrights.AddressConfirmed}
	lease, v := reservePeerVLESS(t, f, x, exitNode, product, source, time.Now().UTC())

	// reservePeerVLESS separates the control subscriber's group. Explicitly
	// grant both groups access to this same AWG input, without sharing an exit.
	f.exec("INSERT INTO group_profiles(group_id,profile_id) SELECT group_id,$1 FROM group_members WHERE user_id IN ($2,$3)", profile, x.userA, x.userB)
	const otherTelegram = syntheticTelegram + 2
	// Give the second owner a distinct, account-limited deadline. Copying
	// the buyer's deadline onto the survivor must be observable.
	controlEnd := time.Now().UTC().Truncate(time.Second).Add(85 * time.Second)
	f.exec(`UPDATE users SET telegram_id=$1,expire_at=$3,enabled_protocols='["xray","amneziawg"]'::jsonb WHERE id=$2`, otherTelegram, x.userB, controlEnd)
	second := newOwnerSimulator(t, f, agent, target, profile, x.userB, otherTelegram)
	second.endpoint.Host = first.endpoint.Host
	a, ka := first.reserve(t, x.userA, "10.66.66.2")
	first.assertDevice(t, a, false)
	firstConfig := first.exportDevice(t, a, ka, serverKey, "", 51820)
	original := agent.lastLease
	b, kb := second.reserve(t, x.userB, "10.66.66.3")
	second.assertDevice(t, b, false)
	secondConfig := second.exportDevice(t, b, kb, serverKey, "", 51820)
	if a.OwnerID == b.OwnerID || a.PublicKey == b.PublicKey || a.DeviceID == b.DeviceID || a.PeerIP == b.PeerIP || agent.acks != 2 {
		t.Fatal("independent AWG identities required")
	}
	writeTunnelProfiles(t, root, map[string]string{"a.conf": firstConfig, "b.conf": secondConfig})
	deadlineA, deadlineB := first.leaseReceipt(t, 1, true), second.leaseReceipt(t, 1, true)
	if deadlineB != controlEnd.Unix() || deadlineA <= deadlineB {
		t.Fatal("owner deadlines not separated")
	}
	ref := func(d awgdevices.Device) awgdevices.PeerRef {
		t.Helper()
		tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal("begin owner proof")
		}
		defer func() { _ = tx.Rollback(f.ctx) }()
		r, err := awgdevices.ResolvePeerTarget(f.ctx, tx, d.Identity)
		if err != nil || r.Target != target || r.Identity != d.Identity || r.DeviceRevision != d.Revision || r.DeliveryRevision != 1 {
			t.Fatal("wrong owner receipt")
		}
		return r
	}
	beforeB := ref(b)
	route, active, crash, retire := abPersonalRoute(t, f, root, agent.transport, a, ref(a), lease, product, exitNode, address, func(r panelapp.AWGPeerRoute, retire func(func())) {
		checkPairGrants(t, f, dir, &v, a, b, beforeB, addresses[1], agent.transport, r, retire)
	})
	closeVLESS := checkPairedExit(t, f, dir, v, agent.transport)
	observe := func(name string, buyer, control bool) {
		t.Helper()
		var peers []awgdevices.Device
		routes := map[string]string{}
		if buyer {
			if first.leaseReceipt(t, 1, true) != deadlineA || ref(a) != route.Peer {
				t.Fatal("changed buyer grant")
			}
			peers = append(peers, a)
			routes[a.PeerIP.String()] = active()
		}
		if control {
			if second.leaseReceipt(t, 1, true) != deadlineB || ref(b) != beforeB {
				t.Fatal("ordinary subscriber receipt changed")
			}
			controlVersion := int64(2)
			if f.abPanel != nil && name == "ab-private-off" {
				controlVersion = 4
			}
			awgGrantRead(t, f, b, controlVersion, "revoked")
			peers = append(peers, b)
			routes[b.PeerIP.String()] = "198.51.100.1"
		}
		first.assertDevice(t, a, !buyer)
		second.assertDevice(t, b, !control)
		data, err := json.Marshal(routes)
		if err != nil {
			t.Fatal("encode A/B observer policy")
		}
		writeE4BridgeFile(t, filepath.Join(root, name+".json"), string(data))
		check(name, peers...)
		for _, p := range []struct {
			d     awgdevices.Device
			live  bool
			until int64
		}{{a, buyer, deadlineA}, {b, control, deadlineB}} {
			raw, err := os.ReadFile(filepath.Join(root, name+"-"+p.d.PeerIP.String()+".until"))
			if !p.live {
				p.until = 0
			}
			if err != nil || string(raw) != strconv.FormatInt(p.until, 10) {
				t.Fatal("kernel deadline differs from owner receipt")
			}
		}
	}
	observe("ab-active", true, true)
	crossed := route
	crossed.Peer = beforeB
	expectAWGGrantStaleAssign(t, f, b, crossed, 2)
	wrong := second.request(a)
	wrong["ownerId"] = x.userB.String()
	wrong["expectedRevision"] = a.Revision
	second.post(t, "revoke", wrong, second.pki.panel, 409, 0)
	awgGrantRead(t, f, a, route.GrantVersion, "assigned")
	observe("ab-refused", true, true)
	if os.Getenv("ICESLAB_E4_AWG_AB_CRASH") == "1" {
		crash()
		if first.leaseReceipt(t, 1, true) != deadlineA || second.leaseReceipt(t, 1, true) != deadlineB || ref(a) != route.Peer || ref(b) != beforeB {
			t.Fatal("route cleanup changed device delivery")
		}
		first.assertDevice(t, a, false)
		second.assertDevice(t, b, false)
		awgGrantRead(t, f, a, route.GrantVersion, "assigned")
		writeE4BridgeMarker(t, filepath.Join(root, "ab-crash.reconciled"))
	}
	withdraw := func(s ownerSimulator, d awgdevices.Device) {
		t.Helper()
		s.revoke(t, d)
		before := agent.calls
		if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, agent); err != nil || agent.calls != before+1 || agent.acks != agent.calls || agent.last.UserID != d.OwnerID.String() || agent.last.BindingID != target.BindingID.String() || agent.last.Version != 2 || len(agent.last.Devices) != 0 || agent.last.Devices == nil {
			t.Fatalf("withdrawal failed=%t calls=%d acks=%d scope=%t version=%d nil=%t devices=%d", err != nil, agent.calls-before, agent.acks, agent.last.UserID == d.OwnerID.String() && agent.last.BindingID == target.BindingID.String(), agent.last.Version, agent.last.Devices == nil, len(agent.last.Devices))
		}
		// Withdrawal advances the delivery revision without issuing a new lease.
		s.leaseReceipt(t, 1, false)
		r := s.receipt(t)
		if r.revision != 2 || !r.idle || r.phase != "withdrawn" || len(r.confirmed) != 0 || r.digest != "" {
			t.Fatal("wrong withdrawal receipt")
		}
	}
	withdraw(first, a)
	// A 409 confirms rejection, not the specific internal cause.
	if original.Snapshot.UserID != a.OwnerID.String() || original.Snapshot.Version != 1 || original.ExpiresAt != deadlineA ||
		!errors.Is(agent.transport.ReconcileAWGDeviceLease(f.ctx, target.NodeID, original), fleet.ErrAgentAWGDevicesStale) || time.Now().Unix() >= deadlineA {
		t.Fatal("old command not rejected before expiry")
	}
	retire()
	observe("ab-awg-off", false, true)
	closeVLESS()
	if f.abPanel != nil {
		f.abPanel.down(t, f, "withdrawn")
		f.abPanel.up(t, f, "withdrawn")
	}
	observe("ab-private-off", false, true)
	withdraw(second, b)
	observe("ab-clean", false, false)
	writeE4BridgeMarker(t, filepath.Join(root, "lease-finish"))
}

func abPersonalRoute(t *testing.T, f productAccessOperator, root string, transport *fleet.UserTransport, d awgdevices.Device, peer awgdevices.PeerRef, lease exitrights.Lease, product, node uuid.UUID, address batchRecoveryAddress, cycle func(panelapp.AWGPeerRoute, func(func()))) (panelapp.AWGPeerRoute, func() string, func(), func()) {
	t.Helper()
	entry := wire.NativeGREEnd{NativeGREPairSide: wire.NativeGREPairSide{NodeID: peer.NodeID, Outer: netip.MustParseAddr("192.0.2.1")}, Generation: uuid.New()}
	exit := wire.NativeGREEnd{NativeGREPairSide: wire.NativeGREPairSide{NodeID: node, Outer: netip.MustParseAddr("192.0.2.2")}, Generation: uuid.New()}
	pair := wire.NativeGREPair{Approved: true, ID: uuid.New(), Entry: entry.NativeGREPairSide, Exit: exit.NativeGREPairSide}
	version := approveNativePair(t, f, pair, 0)
	now := time.Now().UTC()
	r := panelapp.AWGPeerRoute{Peer: peer, ProductID: product, LeaseID: uuid.MustParse(lease.ID), LeaseVersion: int64(lease.Version), PairID: pair.ID, PairVersion: version, AttemptID: uuid.New(), Revision: "1", Entry: entry, Exit: exit, Key: 700, MTU: 1400, IssuedAt: now, ValidUntil: now.Add(29 * time.Second), EntryTable: 1001, EntryPriority: 2001, ExitTable: 1002, ExitPriority: 2002}
	r.Entry.Inner = netip.MustParsePrefix("172.23.0.0/31")
	r.Exit.Inner = netip.MustParsePrefix("172.23.0.1/31")
	agent := &abRouteAgent{root: root, transport: fleet.NativeGRETransport{Agents: transport}, peerRouteAgent: &peerRouteAgent{plans: map[uuid.UUID]wire.NativeGREPlan{}, active: map[uuid.UUID]wire.NativeGREPolicy{}, calls: map[uuid.UUID]int{}, inventory: map[uuid.UUID]wire.NativeGREInventory{entry.NodeID: fixtureGREInventory(entry), node: fixtureGREInventory(exit, netip.MustParseAddr(address.LocalIP))}}}
	if d.Identity != peer.Identity {
		t.Fatal("wrong A/B route owner")
	}
	r.GrantVersion = awgGrantAssign(t, f, d, r, 0)
	router, err := panelapp.NewAWGPeerRouter(f.ctx, f.pool, agent, func(_ context.Context, id awgdevices.Identity) (panelapp.AWGPeerRoute, error) {
		if id != peer.Identity {
			return panelapp.AWGPeerRoute{}, exitrights.ErrNoAccess
		}
		return r, nil
	})
	if err != nil {
		t.Fatal("open A/B route journal")
	}
	t.Cleanup(router.Close)
	installed, err := router.Apply(f.ctx, r, nativegre.Result{})
	if err != nil || installed.AttemptID != r.AttemptID {
		t.Fatal("apply personal route")
	}
	active := func() string {
		t.Helper()
		policy := agent.active[installed.LinkID]
		if len(agent.active) != 1 || policy.Source != netip.PrefixFrom(d.PeerIP, 32) || policy.SNAT.String() != address.LocalIP || !time.Now().Before(r.ValidUntil) {
			t.Fatal("A/B policy mismatch")
		}
		return policy.SNAT.String()
	}
	retire := func() {
		t.Helper()
		awgGrantRead(t, f, d, r.GrantVersion+1, "revoked")
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, f.pool, agent); err != nil || len(agent.active) != 0 {
			t.Fatal("personal route survived withdrawal")
		}
		checkABRouteJournal(t, f, installed, nativegre.Revoked, true, true)
		agent.checkRevocations(t)
	}
	checkABRouteJournal(t, f, installed, nativegre.Active, false, false)
	writeE4BridgeMarker(t, filepath.Join(root, "ab-before.committed"))
	waitE4BridgeMarker(t, filepath.Join(root, "ab-before.probed"))
	cycle(r, func(checkPending func()) {
		awgGrantRead(t, f, d, r.GrantVersion+1, "revoked")
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, f.pool, agent); err == nil {
			t.Fatal("lost receipt accepted")
		}
		checkABRouteJournal(t, f, installed, nativegre.Revoking, false, true)
		checkPending()
		writeE4BridgeMarker(t, filepath.Join(root, "ab-pause"))
		waitE4BridgeMarker(t, filepath.Join(root, "ab-pause.reopened"))
		waitE4BridgeMarker(t, filepath.Join(root, "ab-pause.exit.reopened"))
		if len(agent.original) != 2 || agent.original[0].Fence != agent.firstExit || agent.original[1].Fence != agent.first {
			t.Fatal("missing original prepares")
		}
		for _, cmd := range agent.original {
			if ack, err := agent.transport.Prepare(f.ctx, cmd); !errors.Is(err, fleet.ErrNativeGREPrepareConflict) || ack != (nativegre.Fence{}) || !time.Now().Before(cmd.Fence.ValidUntil) {
				t.Fatal("recovered node accepted stale prepare or expired too early")
			}
		}
		checkABRouteJournal(t, f, installed, nativegre.Revoking, false, true)
		writeE4BridgeMarker(t, filepath.Join(root, "ab-pause.rejected"))
		waitE4BridgeMarker(t, filepath.Join(root, "ab-pause.probed"))
		// Recovery gets a new connection and resolves the registered node
		// from PostgreSQL. It must only retry the unconfirmed entry.
		store := nativegre.NewPostgresStore(f.pool)
		if err := store.RecoverLink(f.ctx, installed.LinkID, time.Now); !errors.Is(err, fleet.ErrNativeGREAttemptMismatch) {
			t.Fatal("missing exact foreign attempt rejection")
		}
		checkABRouteJournal(t, f, installed, nativegre.Revoking, false, true)
		checkPending()
		writeE4BridgeMarker(t, filepath.Join(root, "ab-pause.foreign"))
		if err := store.RecoverLink(f.ctx, installed.LinkID, time.Now); err != nil {
			t.Fatal("entry recovery")
		}
		checkABRouteJournal(t, f, installed, nativegre.Revoked, true, true)
		// RecoverLink used its own registered transport, outside the
		// synthetic inventory wrapper. Advance that view only after the
		// exact journal row has both receipts. No additional RPC.
		agent.observeEntryRecovery(t, installed)
		if err := store.RecoverLink(f.ctx, installed.LinkID, time.Now); err != nil {
			t.Fatal("idempotent recovery")
		}
		writeE4BridgeMarker(t, filepath.Join(root, "ab-recovered"))
	})
	r.LeaseVersion += 3
	r.Revision = "2"
	r.AttemptID = uuid.New()
	r.IssuedAt = time.Now().UTC()
	r.ValidUntil = r.IssuedAt.Add(29 * time.Second)
	r.GrantVersion = awgGrantAssign(t, f, d, r, 2)
	var revoked [2]nativegre.Fence
	if os.Getenv(abInterruptEnv) == "1" {
		installed, revoked = interruptABApply(t, f, root, abApplyInput{Route: r, Previous: installed, Address: netip.MustParseAddr(address.LocalIP)}, router)
		awgGrantRead(t, f, d, r.GrantVersion, "assigned")
		r.Revision = "3"
		r.AttemptID = uuid.New()
		r.IssuedAt = time.Now().UTC()
		r.ValidUntil = r.IssuedAt.Add(29 * time.Second)
		if os.Getenv("ICESLAB_E4_AWG_AB_BUSY") == "1" {
			refreshABAfterBusy(t, f, agent, router, r, installed)
		}
	}
	installed, err = router.Apply(f.ctx, r, installed)
	if err != nil || installed.AttemptID != r.AttemptID {
		t.Fatal("resume personal route")
	}
	checkABRouteJournal(t, f, installed, nativegre.Active, false, false)
	if ack, err := agent.transport.Revoke(f.ctx, agent.first); err != nil || ack != agent.first {
		t.Fatal("late revoke was not idempotent")
	}
	if ack, err := agent.transport.Revoke(f.ctx, agent.firstExit); err != nil || ack != agent.firstExit {
		t.Fatal("late exit revoke was not idempotent")
	}
	if os.Getenv("ICESLAB_E4_AWG_AB_BUSY") == "1" {
		for _, old := range revoked {
			if old.Revision != "2" || installed.Revision != "3" || old.LinkID != installed.LinkID || old.AttemptID == installed.AttemptID || old.PlanSHA256 == installed.PlanSHA256 {
				t.Fatal("AB busy replay-owner")
			}
			if ack, err := agent.transport.Revoke(f.ctx, old); err != nil || ack != old || !time.Now().Before(old.ValidUntil.Truncate(time.Second)) {
				t.Fatal("AB busy replay-receipt")
			}
			checkABRouteJournal(t, f, installed, nativegre.Active, false, false)
		}
		writeE4BridgeMarker(t, filepath.Join(root, "ab-interrupted.replayed"))
	}
	writeE4BridgeMarker(t, filepath.Join(root, "ab-resumed.committed"))
	crash := func() {
		t.Helper()
		expiry := os.Getenv("ICESLAB_E4_AWG_AB_EXPIRY") == "1"
		if expiry && f.abPanel == nil {
			t.Fatal("AB expiry requires stopped panel")
		}
		checkABRouteJournal(t, f, installed, nativegre.Active, false, false)
		var original []byte
		if f.abPanel != nil {
			original = abLeaseState(t, f, r)
			f.abPanel.down(t, f, "joint")
		}
		writeE4BridgeMarker(t, filepath.Join(root, "ab-crash"))
		if f.abPanel != nil {
			for _, side := range []string{"", ".exit"} {
				waitE4BridgeMarker(t, filepath.Join(root, "ab-crash"+side+".killed"))
			}
			f.abPanel.requireOffline(t, f, installed, original, r, false)
			writeE4BridgeMarker(t, filepath.Join(root, "ab-crash.offline"))
			waitE4BridgeMarker(t, filepath.Join(root, "ab-crash.live"))
			f.abPanel.requireOffline(t, f, installed, original, r, false)
			writeE4BridgeMarker(t, filepath.Join(root, "ab-crash.offline.checked"))
			if expiry {
				waitE4BridgeMarker(t, filepath.Join(root, "ab-crash.last"))
				f.abPanel.requireOffline(t, f, installed, original, r, false)
				waitE4BridgeMarker(t, filepath.Join(root, "ab-crash.elapsed"))
				f.abPanel.requireOffline(t, f, installed, original, r, true)
				writeE4BridgeMarker(t, filepath.Join(root, "ab-crash.elapsed.checked"))
			}
		}
		for _, name := range []string{"ab-crash.ready", "ab-crash.exit.ready"} {
			waitE4BridgeMarker(t, filepath.Join(root, name))
		}
		if len(agent.resumed) != 2 || agent.resumed[0].Fence.Side != nativegre.Exit || agent.resumed[1].Fence.Side != nativegre.Entry {
			t.Fatal("missing live A/B prepares")
		}
		for _, cmd := range agent.resumed {
			ack, err := agent.transport.Prepare(f.ctx, cmd)
			if expiry {
				// The panel refuses expired commands locally. The replacement
				// separately replays the exact original at the node.
				if err != fleet.ErrAgentUnconfirmed || ack != (nativegre.Fence{}) || time.Now().Before(cmd.Fence.ValidUntil) {
					t.Fatal("expired prepare not refused locally")
				}
			} else if !errors.Is(err, fleet.ErrNativeGREPrepareConflict) || ack != (nativegre.Fence{}) || !time.Now().Before(cmd.Fence.ValidUntil.Truncate(time.Second)) {
				t.Fatal("crashed route replayed or expired")
			}
		}
		writeE4BridgeMarker(t, filepath.Join(root, "ab-crash.rejected"))
		for _, name := range []string{"ab-crash.done", "ab-crash.exit.done"} {
			waitE4BridgeMarker(t, filepath.Join(root, name))
		}
		checkABRouteJournal(t, f, installed, nativegre.Active, false, false)
		if f.abPanel != nil {
			// Both replacement workers have rejected their stale Prepare commands.
			// The VLESS lease and the durable grant are still independent of this route.
			abRequireClosed(t, f.abPanel.api.addr, f.abPanel.sub.addr, f.abPanel.snapshot)
			f.abPanel.up(t, f, "joint")
			if !bytes.Equal(original, abLeaseState(t, f, r)) {
				t.Fatal("AB joint lease-drift")
			}
		}
		agent.recovered = true
		wantReports := 2
		if expiry {
			// After expiry the guard withdraws directly, without inventory RPC.
			wantReports = 0
		}
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, f.pool, agent); err != nil || len(agent.reports) != wantReports || len(agent.active) != 0 || (!expiry && !time.Now().Before(installed.ValidUntil.Truncate(time.Second))) {
			t.Fatal("recovered route not reconciled before withdrawal")
		}
		agent.checkRevocations(t)
		checkABRouteJournal(t, f, installed, nativegre.Revoked, true, true)
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, f.pool, agent); err != nil {
			t.Fatal("terminal route sweep")
		}
		agent.checkRevocations(t)
	}
	return r, active, crash, retire
}

func (p *abPanelRuntime) requireOffline(t *testing.T, f productAccessOperator, installed nativegre.Result, original []byte, r panelapp.AWGPeerRoute, expired bool) {
	t.Helper()
	if p.api.cmd != nil || p.sub.cmd != nil || (expired && time.Now().Before(installed.ValidUntil)) || (!expired && !time.Now().Before(installed.ValidUntil.Truncate(time.Second))) {
		t.Fatal("AB joint processes")
	}
	for _, side := range []string{"", ".exit"} {
		if _, err := os.Lstat(filepath.Join(p.root, "ab-crash"+side+".closed")); !os.IsNotExist(err) {
			t.Fatal("AB joint early-restart")
		}
	}
	abRequireClosed(t, p.api.addr, p.sub.addr, p.snapshot)
	checkABRouteJournal(t, f, installed, nativegre.Active, false, false)
	if !bytes.Equal(original, abLeaseState(t, f, r)) {
		t.Fatal("AB joint offline-drift")
	}
}
