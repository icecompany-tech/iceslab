package parity_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// The panel, PostgreSQL journal, operator grants and mTLS device delivery
// are real. GRE is simulated. The dual TUN variant also installs kernel fences.
func exerciseMultiAWG(t *testing.T, f productAccessOperator, x productAccessFixture, pki greR2PKI, one, three ownerSimulator, a, b, c awgdevices.Device, check func(string, ...awgdevices.Device)) func(awgdevices.Device) {
	t.Helper()
	target := one.endpoint.Target
	node := uuid.New()
	f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'fixture-peer-exit','192.0.2.92:3333','online',decode(repeat('01',32),'hex'),now())", node)
	f.exec("UPDATE nodes SET cores=jsonb_build_object('cores',jsonb_build_array(jsonb_build_object('name','xray','reservedPorts',jsonb_build_array(jsonb_build_object('owner','service','port',24010,'transport','tcp')))), 'observedAt',clock_timestamp()) WHERE id=$1", node)
	x.node = node
	pairedDir := startPairedExit(t, f, x, pki)
	var paired peerVLESS
	addresses := seedBatchRecoveryInventory(t, f, node)
	addresses = append(addresses, batchRecoveryAddress{ID: exitrights.StableAddressID(node, "eth3", "10.77.0.14"), LocalIP: "10.77.0.14", Interface: "eth3", PublicIP: "208.67.222.222"})
	saveBatchRecoveryInventory(t, f, node, addresses)
	entry := wire.NativeGREEnd{NativeGREPairSide: wire.NativeGREPairSide{NodeID: target.NodeID, Outer: netip.MustParseAddr("192.0.2.1")}, Generation: uuid.New()}
	exit := wire.NativeGREEnd{NativeGREPairSide: wire.NativeGREPairSide{NodeID: node, Outer: netip.MustParseAddr("192.0.2.2")}, Generation: uuid.New()}
	pair := wire.NativeGREPair{Approved: true, ID: uuid.New(), Entry: entry.NativeGREPairSide, Exit: exit.NativeGREPairSide}
	var assigned []netip.Addr
	for _, v := range addresses {
		assigned = append(assigned, netip.MustParseAddr(v.LocalIP))
	}
	pairVersion := approveNativePair(t, f, pair, 0)
	now := time.Now().UTC()
	devices := []awgdevices.Device{a, c, b}
	byID := map[awgdevices.Identity]panelapp.AWGPeerRoute{}
	agent := &peerRouteAgent{plans: map[uuid.UUID]wire.NativeGREPlan{}, active: map[uuid.UUID]wire.NativeGREPolicy{}, calls: map[uuid.UUID]int{},
		inventory: map[uuid.UUID]wire.NativeGREInventory{entry.NodeID: fixtureGREInventory(entry), exit.NodeID: fixtureGREInventory(exit, assigned...)}}
	router, err := panelapp.NewAWGPeerRouter(f.ctx, f.pool, agent, func(_ context.Context, id awgdevices.Identity) (panelapp.AWGPeerRoute, error) { return byID[id], nil })
	if err != nil {
		t.Fatal("create multi-input route journal")
	}
	t.Cleanup(router.Close)
	until1, until3 := one.leaseReceipt(t, 2, true), three.leaseReceipt(t, 1, true)
	checkpoint := func(name string, want1, want3 int64, peers ...awgdevices.Device) {
		t.Helper()
		if os.Getenv("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1" {
			routes := map[string]string{}
			for _, policy := range agent.active {
				src := policy.Source.Addr().String()
				if policy.Source.Bits() != 32 || routes[src] != "" {
					t.Fatal("invalid observer policy")
				}
				routes[src] = policy.SNAT.String()
			}
			data, err := json.Marshal(routes)
			if err != nil || len(routes) != len(peers) {
				t.Fatal("inconsistent observer policy")
			}
			writeE4BridgeFile(t, filepath.Join(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR"), name+".json"), string(data))
		}
		check(name, peers...)
		for iface, want := range map[string]int64{"awg0": want1, "awg3": want3} {
			raw, err := os.ReadFile(filepath.Join(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR"), name+"-"+iface+".until"))
			if err != nil || string(raw) != strconv.FormatInt(want, 10) {
				t.Fatalf("device deadline mismatch at %s", name)
			}
		}
	}
	results := map[awgdevices.Identity]nativegre.Result{}
	apply := func(i, slot int) {
		t.Helper()
		d := devices[i]
		var ref awgdevices.PeerRef
		err := pgx.BeginTxFunc(f.ctx, f.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			ref, err = awgdevices.ResolvePeerTarget(f.ctx, tx, d.Identity)
			return err
		})
		want, revision := one.endpoint.Target, int64(2)
		if i == 2 {
			want, revision = three.endpoint.Target, 1
		}
		if err != nil || ref.Identity != d.Identity || ref.Target != want || ref.DeviceRevision != d.Revision || ref.DeliveryRevision != revision {
			t.Fatal("multi-input peer lacks receipt")
		}
		address := addresses[slot]
		product := uuid.New()
		source := exitrights.AddressAssessment{ID: address.ID.String(), PublicIP: address.PublicIP, State: exitrights.AddressConfirmed}
		var lease exitrights.Lease
		if pairedDir != "" && slot == 0 {
			if d.OwnerID != x.userA || address.LocalIP != "10.77.0.11" {
				t.Fatal("wrong paired exit")
			}
			lease, paired = reservePeerVLESS(t, f, x, node, product, source, now)
		} else {
			lease = personalProtocolLease(t, f.ctx, exitrights.NewStore(f.pool), productAccessFixture{userA: d.OwnerID, node: node}, product, source, now, "amneziawg")
		}
		req := panelapp.AWGPeerRoute{Peer: ref,
			ProductID: product, LeaseID: uuid.MustParse(lease.ID), LeaseVersion: int64(lease.Version), PairID: pair.ID, AttemptID: uuid.New(), Revision: "1", Entry: entry, Exit: exit, Key: 700, MTU: 1400, IssuedAt: now, ValidUntil: now.Add(29 * time.Second), EntryTable: 1001, EntryPriority: 2001, ExitTable: 1002, ExitPriority: 2002}
		req.PairVersion = pairVersion
		req.Entry.Inner = netip.MustParsePrefix(fmt.Sprintf("172.23.0.%d/31", 2*i))
		req.Exit.Inner = netip.MustParsePrefix(fmt.Sprintf("172.23.0.%d/31", 2*i+1))
		offset := uint32(i * 10)
		req.Key += offset
		req.EntryTable += offset
		req.ExitTable += offset
		req.EntryPriority += offset
		req.ExitPriority += offset
		old := byID[d.Identity]
		prior := results[d.Identity]
		if old.GrantVersion != 0 {
			req.Revision = "2"
		}
		req.GrantVersion = awgGrantAssign(t, f, d, req, old.GrantVersion)
		awgGrantRead(t, f, d, req.GrantVersion, "assigned")
		before := len(agent.order)
		if old.GrantVersion != 0 {
			if _, err := router.Apply(f.ctx, old, prior); !errors.Is(err, exitrights.ErrNoAccess) || len(agent.order) != before {
				t.Fatal("old route replay reached transport")
			}
		}
		byID[d.Identity] = req
		r, err := router.Apply(f.ctx, req, prior)
		if err != nil || r.AttemptID != req.AttemptID || r.Revision != req.Revision {
			t.Fatalf("multi-input apply failed at slot %d", slot)
		}
		steps := []string{"prepare-exit", "prepare-entry", "commit-exit", "commit-entry"}
		if old.GrantVersion != 0 {
			if r.LinkID != prior.LinkID {
				t.Fatal("changed durable peer identity")
			}
			steps = append([]string{"revoke-entry", "revoke-exit"}, steps...)
		}
		rule := agent.active[r.LinkID]
		if !slices.Equal(agent.order[before:], steps) || rule.Source != netip.PrefixFrom(d.PeerIP, 32) || rule.SNAT.String() != address.LocalIP {
			t.Fatal("incorrect dual-input route or operation order")
		}
		results[d.Identity] = r
	}
	for i := range devices {
		apply(i, i)
	}
	if len(agent.active) != 3 {
		t.Fatal("expected three independent routes")
	}
	var revokePaired func()
	if pairedDir != "" {
		revokePaired = checkPairedExit(t, f, pairedDir, paired, one.agent.transport)
	}
	checkpoint("dual-triple", until1, until3, a, b, c)
	calls := map[uuid.UUID]int{}
	for _, r := range results {
		calls[r.LinkID] = agent.calls[r.LinkID]
	}
	stable := func() {
		t.Helper()
		if len(agent.active) != len(results) {
			t.Fatal("unexpected route count")
		}
		for id, r := range results {
			rule := agent.active[r.LinkID]
			if agent.calls[r.LinkID] != calls[r.LinkID] || agent.plans[r.LinkID].AttemptID != r.AttemptID || rule != agent.plans[r.LinkID].Policies[0] {
				t.Fatal("neighbor route changed")
			}
			for _, d := range devices {
				if d.Identity == id {
					awgGrantRead(t, f, d, byID[id].GrantVersion, "assigned")
				}
			}
		}
	}
	apply(1, 3)
	moved := results[c.Identity]
	calls[moved.LinkID] = agent.calls[moved.LinkID]
	stable()
	checkpoint("dual-moved", until1, until3, a, b, c)
	retired := func(d awgdevices.Device) {
		t.Helper()
		r, old := results[d.Identity], byID[d.Identity]
		awgGrantRead(t, f, d, old.GrantVersion+1, "revoked")
		delete(byID, d.Identity)
		delete(results, d.Identity)
		before := len(agent.order)
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, f.pool, agent); err != nil || !slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit"}) || agent.calls[r.LinkID] != calls[r.LinkID]+2 {
			t.Fatal("wrong dual-input retirement")
		}
		if _, open := agent.active[r.LinkID]; open {
			t.Fatal("retired route remains active")
		}
		before = len(agent.order)
		if _, err := router.Apply(f.ctx, old, r); err == nil || len(agent.order) != before {
			t.Fatal("stale peer restored")
		}
		stable()
	}
	one.revoke(t, c)
	before := one.agent.calls
	if err := panelapp.ReconcileAWGDevices(f.ctx, f.pool, one.agent); err != nil || one.agent.calls != before+1 || one.agent.last.BindingID != target.BindingID.String() || len(one.agent.last.Devices) != 1 || one.agent.last.Devices[0].DeviceID != a.DeviceID.String() {
		t.Fatal("incorrect dual reduction")
	}
	one.assertDevice(t, c, true)
	one.assertDevice(t, a, false)
	three.assertDevice(t, b, false)
	if one.leaseReceipt(t, 3, true) != until1 || three.leaseReceipt(t, 1, true) != until3 {
		t.Fatal("reduction changed neighbor deadline")
	}
	retired(c)
	checkpoint("dual-reduced", until1, until3, a, b)
	return func(d awgdevices.Device) {
		retired(d)
		switch d.Identity {
		case a.Identity:
			// Check the unchanged deadline before the explicit reissue of B.
			checkpoint("dual-v3", 0, until3, b)
			if revokePaired != nil {
				revokePaired()
			}
			one.assertDevice(t, a, true)
			three.assertDevice(t, b, false)
			if one.leaseReceipt(t, 3, false) != 0 || three.leaseReceipt(t, 1, true) != until3 {
				t.Fatal("withdrawal on awg0 changed the awg3 deadline")
			}
		case b.Identity:
			checkpoint("dual-clean", 0, 0)
			three.assertDevice(t, b, true)
			if one.leaseReceipt(t, 3, false) != 0 || three.leaseReceipt(t, 2, false) != 0 {
				t.Fatal("deadline survived full withdrawal")
			}
		default:
			t.Fatal("unexpected dual withdrawal")
		}
	}
}
