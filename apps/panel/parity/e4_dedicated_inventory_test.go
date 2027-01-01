package parity_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// checkDedicatedInventory is the T09c parity helper. The caller owns the
// product-access stand and invokes it from the dedicated-node PostgreSQL test.
// It intentionally uses only a diagnostic GET: the response is not an
// admission decision and must not expose any owner, lease or address value.
func checkDedicatedInventory(t *testing.T, f productAccessOperator) {
	t.Helper()
	node, sharedNode, otherNode := uuid.New(), uuid.New(), uuid.New()
	for _, fixture := range []struct {
		id     uuid.UUID
		name   string
		listen string
	}{
		{id: node, name: "t09c-inventory-target", listen: "127.0.0.1:41091"},
		{id: sharedNode, name: "t09c-inventory-shared", listen: "127.0.0.1:41092"},
		{id: otherNode, name: "t09c-inventory-other", listen: "127.0.0.1:41093"},
	} {
		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,$2,$3,'online',decode('00','hex'),now())`, fixture.id, fixture.name, fixture.listen)
	}
	f.cleanup(func() {
		f.exec("DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{node, sharedNode, otherNode})
	})

	poolID, candidateID := "t09c-shared-"+uuid.NewString(), uuid.NewString()
	f.exec("INSERT INTO panel.shared_exit_pools(pool_id) VALUES($1)", poolID)
	f.exec(`INSERT INTO panel.shared_exit_candidates
	(pool_id,candidate_id,node_id,public_ip,group_id,weight,capacity,soft_limit,healthy,confirmed)
VALUES($1,$2,$3,'8.8.8.8','',1,1,1,true,true)`, poolID, candidateID, sharedNode.String())
	f.cleanup(func() { f.exec("DELETE FROM panel.shared_exit_pools WHERE pool_id=$1", poolID) })

	personal := reserveDedicatedInventoryLease(t, f, otherNode, exitrights.ScopePersonal, "1.1.1.1")
	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{dedicatedNATAddress(node, "eth0", "10.82.0.45", "9.9.9.9")})
	seedDedicatedRetirement(t, f, node)
	reserveDedicatedInventoryLease(t, f, node, exitrights.ScopeDedicated, "9.9.9.9")
	personal = activateInventoryPersonal(t, f, personal)
	checkInventoryAssignment(t, f, personal, true)
	seedSharedPoolInventory(t, f, node)
	checkInventoryAssignment(t, f, personal, false)

	path := "/api/product-access/dedicated-nodes/" + node.String() + "/preview"
	check := func(inventory string, confirmed, shared, other int64) {
		t.Helper()
		before := dedicatedPreviewState(t, f)
		status, body := f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("inventory preview: HTTP %d", status)
		}
		assertDedicatedInventoryView(t, body, inventory, confirmed, shared, other, 1, 0, 0)
		if before != dedicatedPreviewState(t, f) {
			t.Fatal("inventory preview modified the catalog")
		}
	}
	check("ready", 2, 1, 1)

	// A single ACK or even both ACKs without explicit release leave the NAT
	// address unavailable. Exercise the real store while the inventory is fresh.
	leases := exitrights.NewStore(f.pool)
	action := func() exitrights.LeaseAction {
		return exitrights.LeaseAction{LeaseID: personal.ID, OperationKey: personal.OperationKey, Version: personal.Version}
	}
	var err error
	personal, err = leases.Revoke(f.ctx, action())
	if err != nil || personal.State != exitrights.LeaseWithdrawing {
		t.Fatalf("revoke inventory lease: %v", err)
	}
	for _, side := range []exitrights.LeaseSide{exitrights.LeaseSideEntry, exitrights.LeaseSideExit} {
		personal, err = leases.Cleanup(f.ctx, exitrights.CleanupReceipt{
			LeaseID: personal.ID, OperationKey: personal.OperationKey, Version: personal.Version,
			Side: side, PublicIP: personal.PublicIP, SessionsClosed: true, ForwardsClosed: true,
		})
		if err != nil {
			t.Fatalf("cleanup inventory lease: %v", err)
		}
		check("ready", 2, 1, 1)
	}
	if personal.State != exitrights.LeaseQuarantine {
		t.Fatal("missing quarantine")
	}
	time.Sleep(time.Until(personal.QuarantineUntil))
	personal, err = leases.Release(f.ctx, action())
	if err != nil || personal.State != exitrights.LeaseReleased {
		t.Fatalf("release inventory lease: %v", err)
	}
	check("ready", 2, 1, 0)

	store := addressinventory.New(f.pool)
	ticket, err := store.Begin(f.ctx, node)
	if err != nil || ticket <= 0 {
		t.Fatalf("begin failed inventory poll: %v", err)
	}
	if err := store.MarkFailed(f.ctx, node, ticket, false); err != nil {
		t.Fatalf("mark inventory failed: %v", err)
	}
	check("stale", 0, 0, 0)
}

func activateInventoryPersonal(t *testing.T, f productAccessOperator, l exitrights.Lease) exitrights.Lease {
	t.Helper()
	s := exitrights.NewStore(f.pool)
	var err error
	for _, side := range []exitrights.LeaseSide{exitrights.LeaseSideEntry, exitrights.LeaseSideExit} {
		l, err = s.Apply(f.ctx, exitrights.ApplyReceipt{LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version, Side: side, PublicIP: l.PublicIP}, time.Now().UTC())
		if err != nil {
			t.Fatal("apply synthetic lease", err)
		}
	}
	l, err = s.ConfirmExternalIP(f.ctx, exitrights.ExternalIPProof{LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version, PublicIP: l.PublicIP})
	if err != nil {
		t.Fatal("confirm synthetic exit", err)
	}
	l, err = s.Activate(f.ctx, exitrights.LeaseAction{LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version}, time.Now().UTC())
	if err != nil {
		t.Fatal("activate synthetic exit", err)
	}
	return l
}

func checkInventoryAssignment(t *testing.T, f productAccessOperator, l exitrights.Lease, want bool) {
	t.Helper()
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(f.ctx) }()
	ok, err := exitrights.VerifyAssignment(f.ctx, tx, uuid.MustParse(l.ID), int64(l.Version), uuid.MustParse(l.Product), uuid.MustParse(l.UserID), time.Now().UTC())
	if err != nil || ok != want {
		t.Errorf("late NAT assignment proof valid=%t, want %t, err=%v", ok, want, err)
	}
}

func reserveDedicatedInventoryLease(t *testing.T, f productAccessOperator, node uuid.UUID, scope exitrights.Scope, publicIP string) exitrights.Lease {
	t.Helper()
	owner := uuid.NewString()
	poolID, productID, candidateID := "t09c-lease-"+uuid.NewString(), uuid.NewString(), uuid.NewString()
	acl := exitrights.ACL{PersonalProducts: map[string]bool{productID: true}}
	if scope == exitrights.ScopePersonal {
		acl.PersonalIDs = map[string]bool{candidateID: true}
	} else {
		acl.DedicatedNodeIDs = map[string]bool{node.String(): true}
	}
	lease, err := exitrights.NewStore(f.pool).Reserve(f.ctx, exitrights.LeaseRequest{
		OperationKey: uuid.NewString(),
		Now:          time.Now().UTC(),
		TTL:          5 * time.Minute,
		Quarantine:   10 * time.Millisecond,
		Request: exitrights.Request{
			UserID: owner, PoolID: poolID, Product: productID, Protocol: "xray", ACL: acl,
		},
		Candidate: exitrights.Candidate{
			ID: candidateID, PoolID: poolID, NodeID: node.String(), OwnerID: owner,
			PublicIP: publicIP, Scope: scope, State: exitrights.AddressConfirmed,
			Weight: 1, Capacity: 1, Healthy: true, Confirmed: true,
		},
	})
	if err != nil {
		t.Fatalf("reserve %s inventory fixture: %v", scope, err)
	}
	f.cleanup(func() { f.exec("DELETE FROM panel.exit_leases WHERE id=$1", uuid.MustParse(lease.ID)) })
	return lease
}

func assertDedicatedInventoryView(t *testing.T, body map[string]any, status string, confirmed, shared, other, dedicated, cascades, nativeLinks int64) {
	t.Helper()
	assertExactKeys(t, body, "inventoryStatus", "confirmedIPs", "sharedAddresses", "otherLeases", "dedicatedLeases", "cascades", "nativeLinks", "ordinaryBindings")
	if mapString(body, "inventoryStatus") != status ||
		mapInt64(body, "confirmedIPs") != confirmed ||
		mapInt64(body, "sharedAddresses") != shared ||
		mapInt64(body, "otherLeases") != other ||
		mapInt64(body, "dedicatedLeases") != dedicated ||
		mapInt64(body, "cascades") != cascades ||
		mapInt64(body, "nativeLinks") != nativeLinks || mapInt64(body, "ordinaryBindings") != 0 {
		t.Fatalf("dedicated inventory projection mismatch: status=%q confirmed=%d shared=%d other=%d dedicated=%d cascades=%d native=%d", mapString(body, "inventoryStatus"), mapInt64(body, "confirmedIPs"), mapInt64(body, "sharedAddresses"), mapInt64(body, "otherLeases"), mapInt64(body, "dedicatedLeases"), mapInt64(body, "cascades"), mapInt64(body, "nativeLinks"))
	}
}
