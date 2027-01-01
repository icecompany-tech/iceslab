package parity_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// A reservation chooses the sole confirmed address. Inventory alone must never activate it.
func checkDedicatedInheritance(t *testing.T, f productAccessOperator) {
	t.Helper()
	node := uuid.New()
	owner := uuid.New()
	now := time.Now().UTC()
	first := batchRecoveryAddress{
		ID: exitrights.StableAddressID(node, "eth0", "10.77.0.11"), LocalIP: "10.77.0.11", Interface: "eth0", PublicIP: "1.0.0.1",
	}
	second := batchRecoveryAddress{
		ID: exitrights.StableAddressID(node, "eth1", "10.77.0.12"), LocalIP: "10.77.0.12", Interface: "eth1", PublicIP: "9.9.9.10",
	}
	input := dedicatedInheritanceRequest(node, owner, now)
	input.TTL += time.Nanosecond
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,'t09e-inheritance-node','127.0.0.1:41094','online',decode('00','hex'),now())`, node)
	f.cleanup(func() {
		f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", input.OperationKey)
		f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", node)
		f.exec("DELETE FROM nodes WHERE id=$1", node)
	})

	store := exitrights.NewStore(f.pool)
	if _, err := store.ReserveDedicated(f.ctx, input); err == nil {
		t.Fatal("dedicated reservation succeeded before any inventory snapshot")
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)

	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{first})
	if _, err := store.ReserveDedicated(f.ctx, input); !errors.Is(err, exitrights.ErrLeaseConflict) {
		t.Fatal("dedicated unconfirmed zero revision accepted without retirement")
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)
	// The original config-revision migration initialized previously
	// synchronized nodes at 0/0. Such a node is not a fresh registration.
	f.exec("UPDATE nodes SET last_inbound_sync_at=now(),config_changed_at=now() WHERE id=$1", node)
	if _, err := store.ReserveDedicated(f.ctx, input); !errors.Is(err, exitrights.ErrLeaseConflict) {
		t.Fatal("dedicated legacy zero revision accepted without retirement")
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)
	seedDedicatedRetirement(t, f, node)
	lease, err := store.ReserveDedicated(f.ctx, input)
	if err != nil {
		t.Fatalf("reserve dedicated address from one confirmed host: %v", err)
	}
	if lease.State != exitrights.LeaseReserved || lease.UserID != owner.String() || lease.CandidateID != first.ID.String() || lease.PublicIP != first.PublicIP {
		t.Fatal("dedicated reservation unexpectedly changed state or identity")
	}

	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{first, second})
	action := exitrights.LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}
	store = exitrights.NewStore(f.pool)
	addresses, err := store.DedicatedAddresses(f.ctx, action, input.Request)
	if err != nil {
		t.Fatalf("read dedicated addresses after inventory expansion: %v", err)
	}
	assertDedicatedInheritanceAddresses(t, addresses, first.ID.String(), first.PublicIP, second.ID.String(), second.PublicIP)
	checkSecondaryNATPreview(t, f, second.PublicIP)

	replay, err := store.ReserveDedicated(f.ctx, input)
	if err != nil {
		t.Fatalf("replay dedicated reservation: %v", err)
	}
	if replay.ID != lease.ID || replay.Version != lease.Version || !replay.ExpiresAt.Equal(lease.ExpiresAt) || replay.UserID != lease.UserID || replay.CandidateID != lease.CandidateID || replay.PublicIP != lease.PublicIP {
		t.Fatal("dedicated replay changed durable identity, version or expiry")
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 1)
	replayedAddresses, err := store.DedicatedAddresses(f.ctx, action, input.Request)
	if err != nil {
		t.Fatalf("read dedicated addresses after replay: %v", err)
	}
	assertDedicatedInheritanceAddressesEqual(t, addresses, replayedAddresses)

	foreign := input
	foreign.Request.UserID = uuid.NewString()
	foreign.Candidate.OwnerID = foreign.Request.UserID
	if _, err := store.ReserveDedicated(f.ctx, foreign); err == nil {
		t.Fatal("foreign dedicated replay was accepted")
	}
	if got, err := store.DedicatedAddresses(f.ctx, action, foreign.Request); err == nil || len(got) != 0 {
		t.Fatal("foreign request could read the dedicated inventory")
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 1)
	oldAction := action
	oldAction.Version--
	if _, err := store.DedicatedAddresses(f.ctx, oldAction, input.Request); err == nil {
		t.Fatal("stale dedicated address version was accepted")
	}

	// Neither the next available host nor a new NAT for the same address
	// can replace the reserved primary by replaying the original operation.
	changed := first
	changed.PublicIP = "9.9.9.11"
	for _, snapshot := range [][]batchRecoveryAddress{{second}, {changed, second}} {
		saveBatchRecoveryInventory(t, f, node, snapshot)
		if got, err := store.DedicatedAddresses(f.ctx, action, input.Request); err == nil || len(got) != 0 {
			t.Fatal("unavailable primary was silently replaced")
		}
		if _, err := store.ReserveDedicated(f.ctx, input); err == nil {
			t.Fatal("replay changed the primary")
		}
	}
	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{second, first})
	restored, err := store.DedicatedAddresses(f.ctx, action, input.Request)
	if err != nil {
		t.Fatal("primary did not recover after its inventory returned", err)
	}
	assertDedicatedInheritanceAddressesEqual(t, addresses, restored)

	revoked, err := store.Revoke(f.ctx, action)
	if err != nil {
		t.Fatalf("revoke dedicated inheritance lease: %v", err)
	}
	if revoked.State != exitrights.LeaseWithdrawing {
		t.Fatalf("revoke unexpectedly changed state to %s", revoked.State)
	}
	if _, err := store.DedicatedAddresses(f.ctx, exitrights.LeaseAction{LeaseID: revoked.ID, OperationKey: revoked.OperationKey, Version: revoked.Version}, input.Request); err == nil {
		t.Fatal("dedicated addresses remained available after revoke")
	}
	if _, err := store.ReserveDedicated(f.ctx, input); err == nil {
		t.Fatal("revoked dedicated reservation was replayable")
	}
}

// A second VPS behind the same NAT must see a conflict even though the
// lease's primary IP is different. No second subscription or lease exists.
func checkSecondaryNATPreview(t *testing.T, f productAccessOperator, ip string) {
	t.Helper()
	node := uuid.New()
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,'t09f-neighbour','127.0.0.1:41099','online',decode('00','hex'),now())`, node)
	f.cleanup(func() {
		f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", node)
		f.exec("DELETE FROM nodes WHERE id=$1", node)
	})
	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{{
		ID: exitrights.StableAddressID(node, "eth0", "10.77.0.13"), Interface: "eth0", LocalIP: "10.77.0.13", PublicIP: ip,
	}})
	status, body := f.request(t, true, http.MethodGet, "/api/product-access/dedicated-nodes/"+node.String()+"/preview", nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("neighbour inventory preview: HTTP %d", status)
	}
	assertDedicatedInventoryView(t, body, "ready", 1, 0, 0, 1, 0, 0)
	seedDedicatedRetirement(t, f, node)
	input := dedicatedInheritanceRequest(node, uuid.New(), time.Now().UTC())
	input.OperationKey = uuid.NewString()
	if _, err := exitrights.NewStore(f.pool).ReserveDedicated(f.ctx, input); err != exitrights.ErrLeaseConflict {
		t.Fatalf("secondary public address sold on another node: %v", err)
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)
}

func dedicatedInheritanceRequest(node, owner uuid.UUID, now time.Time) exitrights.LeaseRequest {
	const poolID = "t09e-inheritance-pool"
	const productID = "t09e-inheritance-product"
	return exitrights.LeaseRequest{
		OperationKey: "t09e-inheritance-operation",
		Now:          now,
		TTL:          5 * time.Minute,
		Quarantine:   time.Minute,
		Request: exitrights.Request{
			UserID: owner.String(), PoolID: poolID, Product: productID, Protocol: "xray",
			ACL: exitrights.ACL{PersonalProducts: map[string]bool{productID: true}, DedicatedNodeIDs: map[string]bool{node.String(): true}},
		},
		Candidate: exitrights.Candidate{
			PoolID: poolID, NodeID: node.String(), OwnerID: owner.String(), Scope: exitrights.ScopeDedicated,
			Weight: 1, Capacity: 1,
		},
	}
}

func assertDedicatedInheritanceLeaseCount(t *testing.T, f productAccessOperator, operationKey string, want int) {
	t.Helper()
	var got int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM panel.exit_leases WHERE operation_key=$1", operationKey).Scan(&got); err != nil {
		t.Fatal("read dedicated inheritance lease count: ", err)
	}
	if got != want {
		t.Fatalf("dedicated inheritance lease count=%d, want %d", got, want)
	}
}

func assertDedicatedInheritanceAddresses(t *testing.T, got []exitrights.DedicatedAddress, firstID, firstIP, secondID, secondIP string) {
	t.Helper()
	if len(got) != 2 {
		t.Fatalf("dedicated address count=%d, want 2", len(got))
	}
	if got[0].ID != firstID || got[0].PublicIP != firstIP || !got[0].Primary || got[1].ID != secondID || got[1].PublicIP != secondIP || got[1].Primary {
		t.Fatal("dedicated address primary mapping is wrong")
	}
}

func assertDedicatedInheritanceAddressesEqual(t *testing.T, want, got []exitrights.DedicatedAddress) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("dedicated replay address count=%d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("dedicated replay changed address %d", i)
		}
	}
}
