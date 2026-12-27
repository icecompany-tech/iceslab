package parity_test

import (
	"context"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// exercisePrivateSource replaces the existing ordinary grant. The observer
// runs while both the assignment and the underlying lease are still active.
func exercisePrivateSource(t *testing.T, f productAccessOperator, fixture productAccessFixture, productID, assignmentID uuid.UUID, observeActiveSource func(*testing.T, string)) string {
	t.Helper()
	now := time.Now().UTC()
	const local = "10.77.0.11"
	snapshot := wire.AddressSnapshot{
		Schema: 1, NodeID: fixture.node.String(), Generation: uuid.NewString(), Revision: "1",
		ObservedAt: now.Format(time.RFC3339Nano), Routes: []wire.AddressRoute{},
		Addresses: []wire.AddressObservation{{
			ID:        exitrights.StableAddressID(fixture.node, "eth0", local).String(),
			Interface: "eth0", LocalIP: local, PrefixLength: 24, Up: true, Kind: "host",
			Observations: []wire.AddressProbe{
				{Observer: "observer-a", PublicIP: "1.1.1.1", Status: "ok"},
				{Observer: "observer-b", PublicIP: "1.1.1.1", Status: "ok"},
			},
		}},
	}
	inventory := addressinventory.New(f.pool)
	ticket, err := inventory.Begin(f.ctx, fixture.node)
	if err != nil || ticket <= 0 {
		t.Fatalf("begin private source inventory: %v", err)
	}
	if saved, err := inventory.Save(f.ctx, fixture.node, ticket, snapshot, now); err != nil || !saved {
		t.Fatalf("save private source inventory: %v", err)
	}
	status, addresses, err := exitrights.AssessSnapshot(snapshot, now, addressinventory.MaxAge)
	if err != nil || status != exitrights.InventoryReady || len(addresses) != 1 || addresses[0].State != exitrights.AddressConfirmed {
		t.Fatal("synthetic source was not independently confirmed")
	}
	store := exitrights.NewStore(f.pool)
	lease := personalSourceLease(t, f.ctx, store, fixture, productID, addresses[0], now)
	f.cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM panel.exit_leases WHERE id=$1 AND operation_key=$2", lease.ID, lease.OperationKey); err != nil {
			t.Error("clean up synthetic lease")
		}
	})
	assignment := productaccess.Assignment{
		ID: assignmentID, ProductID: productID, UserID: fixture.userA,
		LeaseID: uuid.MustParse(lease.ID), LeaseVersion: int64(lease.Version), ExpiresAt: lease.ExpiresAt,
	}
	assignment.Version = writePersonalAssignment(t, f, assignment)
	requireNoOrdinarySource(t, f, fixture)

	resolve := func(user, binding uuid.UUID, observed wire.AddressSnapshot, want bool) netip.Addr {
		t.Helper()
		got, err := app.ResolvePersonalXraySource(f.ctx, f.pool, user, binding, fixture.node, observed, time.Now().UTC())
		if want {
			if err != nil || got != netip.MustParseAddr(local) {
				t.Fatalf("expected the confirmed local Xray source: %v", err)
			}
		} else if err == nil || got.IsValid() {
			t.Fatal("an unauthorized or mismatched source was returned")
		}
		return got
	}
	resolve(fixture.userB, fixture.bindingA, snapshot, false)
	resolve(fixture.userA, fixture.bindingB, snapshot, false)
	foreign := snapshot
	foreign.Generation = uuid.NewString()
	resolve(fixture.userA, fixture.bindingA, foreign, false)
	foreign = snapshot
	foreign.Revision = "2"
	resolve(fixture.userA, fixture.bindingA, foreign, false)
	swapped := snapshot
	swapped.Addresses = slices.Clone(snapshot.Addresses)
	swapped.Addresses[0].LocalIP = "10.77.0.12"
	swapped.Addresses[0].ID = exitrights.StableAddressID(fixture.node, "eth0", swapped.Addresses[0].LocalIP).String()
	resolve(fixture.userA, fixture.bindingA, swapped, false)
	swapped.Addresses[0] = snapshot.Addresses[0]
	swapped.Addresses[0].Observations = slices.Clone(snapshot.Addresses[0].Observations)
	for i := range swapped.Addresses[0].Observations {
		swapped.Addresses[0].Observations[i].PublicIP = "8.8.8.8"
	}
	resolve(fixture.userA, fixture.bindingA, swapped, false)
	// An unchanged caller snapshot must not bypass a newer operator
	// expectation. Explicitly clear it and confirm the restored grant.
	resolve(fixture.userA, fixture.bindingA, snapshot, true)
	changeExpectation := func(version int64, ip, state string) {
		t.Helper()
		err := pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
			inv, err := addressinventory.ChangeExpectation(f.ctx, tx, addressinventory.ExpectationChange{
				Node: fixture.node, Address: uuid.MustParse(addresses[0].ID), Generation: uuid.MustParse(snapshot.Generation),
				Revision: snapshot.Revision, Version: version, IP: ip,
			}, kernel.SystemClock{})
			if err != nil {
				return err
			}
			if inv.ExpectationVersion != strconv.FormatInt(version+1, 10) || len(inv.Addresses) != 1 ||
				inv.Addresses[0].ExpectedIP != ip || inv.Addresses[0].State != state {
				t.Fatal("unexpected personal source expectation projection")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("change personal source expectation: %v", err)
		}
	}
	changeExpectation(0, "8.8.8.8", "conflict")
	resolve(fixture.userA, fixture.bindingA, snapshot, false)
	changeExpectation(1, "", "confirmed")
	localIP := resolve(fixture.userA, fixture.bindingA, snapshot, true)
	observeActiveSource(t, localIP.String())
	resolve(fixture.userA, fixture.bindingA, snapshot, true)

	// Revoke the assignment first. The still-valid lease alone cannot grant
	// a personal source or reopen the ordinary path.
	assignment.Revoked = true
	writePersonalAssignment(t, f, assignment)
	resolve(fixture.userA, fixture.bindingA, snapshot, false)
	requireNoOrdinarySource(t, f, fixture)
	if _, err := store.Revoke(f.ctx, exitrights.LeaseAction{
		LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version,
	}); err != nil {
		t.Fatalf("withdraw the synthetic lease: %v", err)
	}
	return localIP.String()
}

func personalSourceLease(t *testing.T, ctx context.Context, store *exitrights.Store, fixture productAccessFixture, product uuid.UUID, address exitrights.AddressAssessment, now time.Time) exitrights.Lease {
	t.Helper()
	return personalProtocolLease(t, ctx, store, fixture, product, address, now, "xray")
}

func personalProtocolLease(t *testing.T, ctx context.Context, store *exitrights.Store, fixture productAccessFixture, product uuid.UUID, address exitrights.AddressAssessment, now time.Time, protocol string) exitrights.Lease {
	t.Helper()
	lease, err := store.Reserve(ctx, personalLeaseRequest(fixture, product, address, now, protocol))
	if err != nil {
		t.Fatalf("reserve synthetic source: %v", err)
	}
	return activatePersonalLease(t, ctx, store, lease, address, now)
}

func personalLeaseRequest(fixture productAccessFixture, product uuid.UUID, address exitrights.AddressAssessment, now time.Time, protocol string) exitrights.LeaseRequest {
	const pool = "private-source"
	return exitrights.LeaseRequest{
		OperationKey: uuid.NewString(), Now: now, TTL: 5 * time.Minute, Quarantine: time.Minute,
		Request: exitrights.Request{
			UserID: fixture.userA.String(), PoolID: pool, Product: product.String(), Protocol: protocol,
			ACL: exitrights.ACL{
				PersonalProducts: map[string]bool{product.String(): true},
				PersonalIDs:      map[string]bool{address.ID: true},
			},
		},
		Candidate: exitrights.Candidate{
			ID: address.ID, PoolID: pool, NodeID: fixture.node.String(), OwnerID: fixture.userA.String(),
			Scope: exitrights.ScopePersonal, PublicIP: address.PublicIP, State: address.State,
			Weight: 1, Capacity: 1, Healthy: true, Confirmed: true,
		},
	}
}

func activatePersonalLease(t *testing.T, ctx context.Context, store *exitrights.Store, lease exitrights.Lease, address exitrights.AddressAssessment, now time.Time) exitrights.Lease {
	t.Helper()
	var err error
	for _, side := range []exitrights.LeaseSide{exitrights.LeaseSideEntry, exitrights.LeaseSideExit} {
		lease, err = store.Apply(ctx, exitrights.ApplyReceipt{
			LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: side, PublicIP: address.PublicIP,
		}, now)
		if err != nil {
			t.Fatalf("record %s source receipt: %v", side, err)
		}
	}
	lease, err = store.ConfirmExternalIP(ctx, exitrights.ExternalIPProof{
		LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: address.PublicIP,
	})
	if err != nil {
		t.Fatalf("record external IP proof: %v", err)
	}
	lease, err = store.Activate(ctx, exitrights.LeaseAction{
		LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version,
	}, now)
	if err != nil || lease.State != exitrights.LeaseActive {
		t.Fatalf("activate synthetic source: %v", err)
	}
	return lease
}

func writePersonalAssignment(t *testing.T, f productAccessOperator, change productaccess.Assignment) int64 {
	t.Helper()
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := productaccess.Lock(f.ctx, tx); err != nil {
		t.Fatal(err)
	}
	policy, err := productaccess.Load(f.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(policy.Assignments, func(a productaccess.Assignment) bool { return a.ID == change.ID })
	if i < 0 {
		t.Fatal("missing ordinary assignment")
	}
	previous := policy.Assignments[i]
	if previous.Denied || previous.Revoked || previous.UserID != change.UserID || previous.ProductID != change.ProductID {
		t.Fatal("expected the same allowed user and product")
	}
	if change.Revoked {
		if previous.LeaseID != change.LeaseID || previous.LeaseVersion != change.LeaseVersion || previous.Version != change.Version {
			t.Fatal("private assignment changed before withdrawal")
		}
	} else if previous.LeaseID != uuid.Nil {
		t.Fatal("expected an ordinary grant before private authorization")
	}
	verified, err := exitrights.VerifyAssignment(f.ctx, tx, change.LeaseID, change.LeaseVersion, change.ProductID, change.UserID, time.Now().UTC())
	if err != nil || !verified {
		t.Fatalf("assignment must have independent lease evidence: %v", err)
	}
	version, err := productaccess.WriteAssignment(f.ctx, tx, change, previous.Version)
	if err != nil || version != previous.Version+1 {
		t.Fatalf("write private assignment: %v", err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	return version
}

func requireNoOrdinarySource(t *testing.T, f productAccessOperator, fixture productAccessFixture) {
	t.Helper()
	// The unrelated B binding is still live. A must be absent from the
	// ordinary user reconcile, node admission and full roster projections.
	assertProductAccessScopes(t, f, fixture, map[uuid.UUID][]uuid.UUID{
		fixture.userA: {fixture.bindingB}, fixture.userB: {fixture.bindingB},
	})
}
