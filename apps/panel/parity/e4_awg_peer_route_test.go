package parity_test

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// GRE agent measurements and resource reports are synthetic. The directed
// pair and per-device approvals pass through the actual operator API.
// The AWG device receipt, inventory, leases and GRE journal use the paired
// test's actual config-only agent and disposable PostgreSQL.
type peerRouteAgent struct {
	inventory map[uuid.UUID]wire.NativeGREInventory
	plans     map[uuid.UUID]wire.NativeGREPlan
	active    map[uuid.UUID]wire.NativeGREPolicy
	calls     map[uuid.UUID]int
	order     []string
	afterExit func()
	failExit  uuid.UUID
	revoked   []nativegre.Fence
}

func (a *peerRouteAgent) ReadInventory(_ context.Context, id uuid.UUID) (wire.NativeGREInventory, error) {
	s, ok := a.inventory[id]
	if !ok {
		return wire.NativeGREInventory{}, wire.ErrNativeGREUnready
	}
	return s, nil
}
func (a *peerRouteAgent) Prepare(_ context.Context, r nativegre.PrepareRequest) (nativegre.Fence, error) {
	f := r.Fence
	if len(r.Plan.Policies) != 1 {
		return nativegre.Fence{}, nativegre.ErrReceipt
	}
	a.calls[f.LinkID]++
	a.plans[f.LinkID] = r.Plan
	a.inventory[f.NodeID] = *greFixtureTransition(a.inventory[f.NodeID], r.Plan, f, wire.NativeGREPreparePath)
	a.order = append(a.order, "prepare-"+string(f.Side))
	return f, nil
}
func (a *peerRouteAgent) Probe(_ context.Context, f nativegre.Fence) (wire.NativeGREACK, error) {
	a.calls[f.LinkID]++
	p := a.plans[f.LinkID]
	rule := p.Policies[0]
	return wire.NativeGREACK{NodeID: f.NodeID, Generation: f.Generation, PlanSHA256: f.PlanSHA256, Revision: f.Revision, ObservedAt: time.Now().UTC(), OuterMTU: 1500, KernelGRE: true, PeerRoute: true, ReturnPath: true, PMTUAndMSS: true, Protocol47: true,
		Egress: []wire.NativeGREEgressACK{{Source: rule.Source, SNAT: rule.SNAT, TCP: true, UDP: true, ICMP: true}}}, nil
}
func (a *peerRouteAgent) Commit(_ context.Context, r nativegre.CommitRequest) (nativegre.Fence, error) {
	f := r.Fence
	a.calls[f.LinkID]++
	a.order = append(a.order, "commit-"+string(f.Side))
	if f.Side == nativegre.Entry {
		if r.ExitCommitted == nil {
			return nativegre.Fence{}, nativegre.ErrReceipt
		}
		a.active[f.LinkID] = a.plans[f.LinkID].Policies[0]
	} else if a.afterExit != nil {
		a.afterExit()
		a.afterExit = nil
	}
	a.inventory[f.NodeID] = *greFixtureTransition(a.inventory[f.NodeID], a.plans[f.LinkID], f, wire.NativeGRECommitPath)
	return f, nil
}
func (a *peerRouteAgent) Revoke(_ context.Context, f nativegre.Fence) (nativegre.Fence, error) {
	a.order = append(a.order, "revoke-"+string(f.Side))
	a.calls[f.LinkID]++
	if f.Side == nativegre.Entry {
		delete(a.active, f.LinkID)
	}
	a.revoked = append(a.revoked, f)
	if f.Side == nativegre.Exit && f.LinkID == a.failExit {
		a.failExit = uuid.Nil
		return nativegre.Fence{}, context.DeadlineExceeded
	}
	a.inventory[f.NodeID] = *greFixtureTransition(a.inventory[f.NodeID], a.plans[f.LinkID], f, wire.NativeGRERevokePath)
	return f, nil
}

func exerciseAWGPeerRoutes(t *testing.T, f productAccessOperator, fixture productAccessFixture, target awgdevices.Target, first, second awgdevices.Device, ack int64) (func(func()), func(int64)) {
	node := uuid.New()
	f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'fixture-peer-exit','192.0.2.92:3333','online',decode(repeat('01',32),'hex'),now())", node)
	f.exec("UPDATE nodes SET cores=jsonb_build_object('cores',jsonb_build_array(jsonb_build_object('name','xray','reservedPorts',jsonb_build_array(jsonb_build_object('owner','service','port',24010,'transport','tcp')))), 'observedAt',clock_timestamp()) WHERE id=$1", node)
	addresses := seedBatchRecoveryInventory(t, f, node)
	now := time.Now().UTC()
	entry := wire.NativeGREEnd{NativeGREPairSide: wire.NativeGREPairSide{NodeID: target.NodeID, Outer: netip.MustParseAddr("192.0.2.1")}, Generation: uuid.New()}
	exit := wire.NativeGREEnd{NativeGREPairSide: wire.NativeGREPairSide{NodeID: node, Outer: netip.MustParseAddr("192.0.2.2")}, Generation: uuid.New()}
	pair := wire.NativeGREPair{Approved: true, ID: uuid.New(), Entry: entry.NativeGREPairSide, Exit: exit.NativeGREPairSide}
	var assigned []netip.Addr
	for _, v := range addresses {
		assigned = append(assigned, netip.MustParseAddr(v.LocalIP))
	}
	var paired peerVLESS
	makeRoute := func(d awgdevices.Device, slot int) panelapp.AWGPeerRoute {
		var ref awgdevices.PeerRef
		err := pgx.BeginTxFunc(f.ctx, f.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			ref, err = awgdevices.ResolvePeerTarget(f.ctx, tx, d.Identity)
			return err
		})
		if err != nil || ref.Identity != d.Identity || ref.Target != target || ref.DeviceRevision != d.Revision || ref.DeliveryRevision != ack {
			t.Fatal("entry discovery did not match the acknowledged AWG device")
		}
		address := addresses[slot]
		product := uuid.New()
		source := exitrights.AddressAssessment{ID: address.ID.String(), PublicIP: address.PublicIP, State: exitrights.AddressConfirmed}
		var lease exitrights.Lease
		if slot == 2 {
			lease, paired = reservePeerVLESS(t, f, fixture, node, product, source, now)
		} else {
			lease = personalProtocolLease(t, f.ctx, exitrights.NewStore(f.pool), productAccessFixture{userA: d.OwnerID, node: node}, product, source, now, "amneziawg")
		}
		req := panelapp.AWGPeerRoute{Peer: ref,
			ProductID: product, LeaseID: uuid.MustParse(lease.ID), LeaseVersion: int64(lease.Version), PairID: pair.ID, AttemptID: uuid.New(), Revision: "1", Entry: entry, Exit: exit, Key: 700, MTU: 1400, IssuedAt: now, ValidUntil: now.Add(29 * time.Second), EntryTable: 1001, EntryPriority: 2001, ExitTable: 1002, ExitPriority: 2002}
		req.Entry.Inner = netip.MustParsePrefix("172.23.0.0/31")
		req.Exit.Inner = netip.MustParsePrefix("172.23.0.1/31")
		if slot == 1 {
			req.Entry.Inner = netip.MustParsePrefix("172.23.0.2/31")
			req.Exit.Inner = netip.MustParsePrefix("172.23.0.3/31")
			req.EntryTable += 10
			req.ExitTable += 10
			req.EntryPriority += 10
			req.ExitPriority += 10
			req.Key++
		}
		return req
	}
	a, b, next := makeRoute(first, 0), makeRoute(second, 1), makeRoute(first, 2)
	a.PairVersion = checkNativePairControls(t, f, pair)
	b.PairVersion, next.PairVersion = a.PairVersion, a.PairVersion
	priorB := checkAWGGrantDenials(t, f, second, b, fixture.group)
	checkAWGGrantNegatives(t, f, first, a)
	awgGrantRead(t, f, first, 0, "unassigned")
	a.GrantVersion = awgGrantAssign(t, f, first, a, 0)
	b.GrantVersion = awgGrantAssign(t, f, second, b, priorB)
	awgGrantRead(t, f, first, 1, "assigned")
	awgGrantRead(t, f, second, b.GrantVersion, "assigned")
	next.Revision = "2"
	desired := map[awgdevices.Identity]panelapp.AWGPeerRoute{first.Identity: a, second.Identity: b}
	agent := &peerRouteAgent{plans: map[uuid.UUID]wire.NativeGREPlan{}, active: map[uuid.UUID]wire.NativeGREPolicy{}, calls: map[uuid.UUID]int{}}
	agent.inventory = map[uuid.UUID]wire.NativeGREInventory{
		entry.NodeID: fixtureGREInventory(entry),
		exit.NodeID:  fixtureGREInventory(exit, assigned...),
	}
	cfg := f.pool.Config()
	cfg.MaxConns = 1
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	reads, err := pgxpool.NewWithConfig(f.ctx, cfg)
	if err != nil {
		t.Fatal("create single-session test pool")
	}
	t.Cleanup(reads.Close)
	var onRead func()
	router, err := panelapp.NewAWGPeerRouter(f.ctx, reads, agent, func(_ context.Context, id awgdevices.Identity) (panelapp.AWGPeerRoute, error) {
		if onRead != nil {
			run := onRead
			onRead = nil
			run()
		}
		current := desired[id]
		zone := time.FixedZone("route fixture", 3*3600)
		current.IssuedAt = current.IssuedAt.In(zone)
		current.ValidUntil = current.ValidUntil.In(zone)
		return current, nil
	})
	if err != nil {
		t.Fatal("create route journal")
	}
	t.Cleanup(router.Close)
	apply := func(route panelapp.AWGPeerRoute, prior nativegre.Result) nativegre.Result {
		t.Helper()
		got, err := router.Apply(f.ctx, route, prior)
		if err != nil || got.Revision != route.Revision || got.AttemptID != route.AttemptID {
			t.Fatalf("peer route apply revision %s: %v", route.Revision, err)
		}
		return got
	}
	unapproved := a
	unapproved.GrantVersion = 0
	if _, err := router.Apply(f.ctx, unapproved, nativegre.Result{}); !errors.Is(err, exitrights.ErrNoAccess) || len(agent.order) != 0 {
		t.Fatal("missing grant version reached transport")
	}
	wrong := a
	wrong.PairVersion = 0
	if _, err := router.Apply(f.ctx, wrong, nativegre.Result{}); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != 0 {
		t.Fatal("missing pair version reached transport")
	}
	wrong = a
	wrong.Exit.Outer = netip.MustParseAddr("192.0.2.45")
	if _, err := router.Apply(f.ctx, wrong, nativegre.Result{}); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != 0 {
		t.Fatal("different pair endpoints reached transport")
	}
	fresh := agent.inventory[node]
	expired := fresh
	expired.ObservedAt = now.Add(-wire.NativeGREInventoryMaxAge)
	agent.inventory[node] = expired
	if _, err := router.Apply(f.ctx, a, nativegre.Result{}); err == nil || len(agent.order) != 0 {
		t.Fatal("expired exit inventory reached prepare")
	}
	agent.inventory[node] = fresh
	old := apply(a, nativegre.Result{})
	checkAWGPorts(t, f, first, a)
	other := apply(b, nativegre.Result{})
	bCalls := agent.calls[other.LinkID]
	checkNeighbor := func() {
		t.Helper()
		peer := agent.active[other.LinkID]
		if agent.calls[other.LinkID] != bCalls || peer.Source != netip.PrefixFrom(second.PeerIP, 32) || peer.SNAT.String() != addresses[1].LocalIP {
			t.Fatal("a change to A modified the neighbor route")
		}
	}
	checkNeighbor()
	if old.LinkID == other.LinkID || agent.active[old.LinkID].SNAT.String() != addresses[0].LocalIP {
		t.Fatal("incorrect initial peer routes")
	}
	checkOtherExit(t, f, first, a)
	next.GrantVersion = awgGrantAssign(t, f, first, next, a.GrantVersion)
	expectAWGGrantStaleAssign(t, f, first, a, a.GrantVersion)
	previousCalls := len(agent.order)
	if _, err := router.Apply(f.ctx, a, old); !errors.Is(err, exitrights.ErrNoAccess) || len(agent.order) != previousCalls {
		t.Fatal("superseded admin decision reached transport")
	}
	desired[first.Identity] = next
	stale := old
	stale.PlanSHA256 = "different"
	before := len(agent.order)
	if _, err := router.Apply(f.ctx, next, stale); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != before {
		t.Fatal("stale replace touched existing route")
	}
	if _, err := router.Apply(f.ctx, next, other); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != before {
		t.Fatal("foreign route accepted")
	}
	moved := apply(next, old)
	if moved.LinkID != old.LinkID || agent.active[moved.LinkID].SNAT.String() != addresses[2].LocalIP || agent.active[moved.LinkID].Source != netip.PrefixFrom(first.PeerIP, 32) ||
		!slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit", "prepare-exit", "prepare-entry", "commit-exit", "commit-entry"}) {
		t.Fatal("peer move skipped withdrawal or selected wrong address")
	}
	paired.confirm(t, f, agent.active[moved.LinkID].SNAT.String())
	before = len(agent.order)
	if apply(next, old) != moved || len(agent.order) != before {
		t.Fatal("exact replay reinstalled the route")
	}
	if err := router.Withdraw(f.ctx, first.Identity, old.Revision); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != before {
		t.Fatal("late withdrawal affected new route")
	}
	checkNeighbor()
	if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, reads, agent); err != nil || len(agent.order) != before {
		t.Fatal("fresh active routes changed during verification")
	}
	checkNeighbor()
	during := func(revoke func()) {
		t.Helper()
		// The replacing AWG set is applying. The prior receipt still
		// contains B, but A is revoked before the agent returns its ACK.
		onRead = revoke
		if _, err := router.Apply(f.ctx, b, other); !errors.Is(err, nativegre.ErrSupersededRequest) || onRead != nil {
			t.Fatal("transitional roster was accepted for issuance")
		}
		checkNeighbor()
	}
	return during, func(reduced int64) {
		t.Helper()
		awgGrantRead(t, f, first, next.GrantVersion+1, "revoked")
		awgGrantRead(t, f, second, b.GrantVersion, "assigned")
		delayed := b
		onRead = func() { b.Peer.DeliveryRevision = reduced; desired[second.Identity] = b }
		if _, err := router.Apply(f.ctx, delayed, other); !errors.Is(err, nativegre.ErrSupersededRequest) || onRead != nil {
			t.Fatal("delayed neighbor not rejected")
		}
		checkNeighbor()
		// Revoked A cannot return. Loss of entitlement must not prevent cleanup.
		if _, err := router.Apply(f.ctx, next, moved); err == nil {
			t.Fatal("revoked device reopened")
		}
		delete(desired, first.Identity)
		// A new worker has no authority callback and no reference to the
		// issuer. Lose the exit ACK after entry closes, then recover from
		// the committed journal using another connection pool.
		before = len(agent.order)
		calls := agent.calls[moved.LinkID]
		count := len(agent.revoked)
		agent.failExit = moved.LinkID
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, reads, agent); err == nil ||
			!slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit"}) ||
			len(agent.revoked) != count+2 || agent.calls[moved.LinkID] != calls+2 {
			t.Fatal("missing or unreported partial withdrawal")
		}
		for _, ack := range agent.revoked[count:] {
			if ack.LinkID != moved.LinkID || ack.Revision != moved.Revision || ack.PlanSHA256 != moved.PlanSHA256 {
				t.Fatal("withdrawal used stale or unrelated fence")
			}
		}
		checkNeighbor()
		recovery := nativegre.New(nativegre.NewPostgresStore(f.pool), agent, nil, time.Now)
		if err := recovery.Recover(f.ctx, moved.LinkID); err != nil ||
			!slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit", "revoke-exit"}) ||
			agent.revoked[count+2] != agent.revoked[count+1] {
			t.Fatal("recovery did not retry exactly the missing exit fence")
		}
		before = len(agent.order)
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, reads, agent); err != nil || len(agent.order) != before {
			t.Fatal("repeated verification touched a terminal or unrelated route")
		}
		if err := recovery.Recover(f.ctx, moved.LinkID); err != nil || len(agent.order) != before {
			t.Fatal("repeated recovery was not idempotent")
		}
		paired.afterAWGWithdrawal(t, f)
		writeE4BridgeMarker(t, filepath.Join(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR"), "peer-pair.checked"))
		writeE4BridgeMarker(t, filepath.Join(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR"), "peer-withdrawal.checked"))
		checkNeighbor()
		if len(agent.active) != 1 {
			t.Fatal("peer A survived revoke")
		}
		if apply(b, other) != other || agent.calls[other.LinkID] != bCalls {
			t.Fatal("fresh AWG receipt interrupted neighboring route")
		}
		// A revoke followed by identical rights is still a different
		// decision. Even the fresh decision must not inherit an old ACK.
		before = len(agent.order)
		revoked := awgGrantRevoke(t, f, second, b.GrantVersion)
		b.GrantVersion = awgGrantAssign(t, f, second, b, revoked)
		desired[second.Identity] = b
		if _, err := router.Apply(f.ctx, b, other); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != before {
			t.Fatal("a new grant inherited the old approval")
		}
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, reads, agent); err != nil || !slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit"}) || len(agent.active) != 0 {
			t.Fatal("old approval was not withdrawn after revoke and reassignment")
		}
		b.Revision = "2"
		b.AttemptID = uuid.New()
		desired[second.Identity] = b
		other = apply(b, other)
		// Revocation and reapproval between sweeps must invalidate both the
		// old command and the old ACK even with identical endpoints.
		before = len(agent.order)
		v := revokeNativePair(t, f, pair, b.PairVersion)
		rotating := pair
		rotating.Exit.Outer = netip.MustParseAddr("192.0.2.88")
		expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairRotatePayload(rotating, v), f.origin, http.StatusConflict)
		if _, err := router.Apply(f.ctx, b, other); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != before {
			t.Fatal("revoked pair admitted")
		}
		v = approveNativePair(t, f, pair, v)
		if _, err := router.Apply(f.ctx, b, other); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != before {
			t.Fatal("stale pair command admitted")
		}
		b.PairVersion = v
		desired[second.Identity] = b
		if _, err := router.Apply(f.ctx, b, other); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.order) != before {
			t.Fatal("new pair inherited an old receipt")
		}
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, reads, agent); err != nil || !slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit"}) || len(agent.active) != 0 {
			t.Fatal("obsolete pair approval not withdrawn")
		}
		b.Revision = "3"
		b.AttemptID = uuid.New()
		desired[second.Identity] = b
		other = apply(b, other)
		// Entry has closed, but the exit ACK is still missing. A changed
		// address must remain blocked until recovery closes the other side.
		v = revokeNativePair(t, f, pair, b.PairVersion)
		agent.failExit = other.LinkID
		before = len(agent.order)
		if err := panelapp.ReconcileAWGPeerRoutes(f.ctx, reads, agent); err == nil || !slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit"}) {
			t.Fatal("missing partial pair withdrawal")
		}
		expectNativePairStatus(t, f, true, http.MethodPut, nativePairPath(pair.ID), nativePairRotatePayload(rotating, v), f.origin, http.StatusConflict)
		if err := recovery.Recover(f.ctx, other.LinkID); err != nil || !slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit", "revoke-exit"}) {
			t.Fatal("partial pair recovery did not close exit")
		}
		b.PairVersion = approveNativePair(t, f, pair, v)
		b.Revision = "4"
		b.AttemptID = uuid.New()
		desired[second.Identity] = b
		other = apply(b, other)
		// If the control plane removes approval between exit and entry commit,
		// the entry must never open. Both sides of that replacement are fenced.
		b.Revision = "5"
		b.AttemptID = uuid.New()
		desired[second.Identity] = b
		before = len(agent.order)
		agent.afterExit = func() { delete(desired, second.Identity) }
		if _, err := router.Apply(f.ctx, b, other); !errors.Is(err, nativegre.ErrStaleRevision) || len(agent.active) != 0 ||
			!slices.Equal(agent.order[before:], []string{"revoke-entry", "revoke-exit", "prepare-exit", "prepare-entry", "commit-exit", "revoke-entry", "revoke-exit"}) {
			t.Fatal("lost route approval did not fence entry")
		}
		awgGrantRevoke(t, f, second, b.GrantVersion)
		awgGrantRead(t, f, second, b.GrantVersion+1, "revoked")
		desired[second.Identity] = b
		before = len(agent.order)
		if _, err := router.Apply(f.ctx, b, other); !errors.Is(err, exitrights.ErrNoAccess) || len(agent.order) != before {
			t.Fatal("revoked grant reached transport")
		}
		expectAWGGrantStatus(t, f, true, "PUT", awgGrantPath(second.DeviceID), map[string]any{
			"action": "revoke", "expectedVersion": b.GrantVersion,
		}, f.origin, http.StatusConflict)
		checkPairRotation(t, f, pair, b.PairVersion)
		writeE4BridgeMarker(t, filepath.Join(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR"), "peer-route.checked"))
	}
}

func checkOtherExit(t *testing.T, f productAccessOperator, d awgdevices.Device, route panelapp.AWGPeerRoute) {
	t.Helper()
	node := uuid.New()
	f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'fixture-other-exit','192.0.2.94:3333','online',decode(repeat('03',32),'hex'),now())", node)
	address := batchRecoveryAddress{ID: exitrights.StableAddressID(node, "eth0", "10.77.0.17"), LocalIP: "10.77.0.17", Interface: "eth0", PublicIP: "8.8.4.4"}
	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{address})
	source := exitrights.AddressAssessment{ID: address.ID.String(), PublicIP: address.PublicIP, State: exitrights.AddressConfirmed}
	lease := personalProtocolLease(t, f.ctx, exitrights.NewStore(f.pool), productAccessFixture{userA: d.OwnerID, node: node}, uuid.New(), source, time.Now().UTC(), "amneziawg")
	route.LeaseID, route.LeaseVersion = uuid.MustParse(lease.ID), int64(lease.Version)
	expectAWGGrantStaleAssign(t, f, d, route, route.GrantVersion)
	awgGrantRead(t, f, d, route.GrantVersion, "assigned")
}
