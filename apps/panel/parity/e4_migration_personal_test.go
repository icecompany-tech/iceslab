package parity_test

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// t276ReservePersonal starts with A's ordinary version-1 assignment to bindingA.
// The inventory and activation receipts are fixture evidence for the panel.
func t276ReservePersonal(t *testing.T, f productAccessOperator, x productAccessFixture, productA, assignmentA uuid.UUID) exitrights.Lease {
	t.Helper()
	status, catalog := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
	if status != http.StatusOK || productAccessAssignmentVersion(t, catalog, assignmentA) != 1 {
		t.Fatal("personal migration requires A's version-1 assignment")
	}

	// The synthetic entry supports independent sources for different users.
	// Retain any other capabilities already set up by the caller.
	f.exec("UPDATE nodes SET cores=(CASE WHEN jsonb_typeof(cores)='object' THEN cores ELSE '{}'::jsonb END) || $1::jsonb WHERE id=$2",
		`{"personalSourceV1":true,"sharedSourceV1":true}`, x.node)

	const local, public = "10.77.0.11", "1.1.1.1"
	now := time.Now().UTC().Truncate(time.Microsecond)
	addressID := exitrights.StableAddressID(x.node, "eth0", local).String()
	snapshot := wire.AddressSnapshot{
		Schema: 1, NodeID: x.node.String(), Generation: uuid.NewString(), Revision: "1",
		Routes: []wire.AddressRoute{},
		Addresses: []wire.AddressObservation{{
			ID: addressID, Interface: "eth0", LocalIP: local, PrefixLength: 32, Up: true, Kind: "host",
			Observations: []wire.AddressProbe{
				{Observer: "observer-a", PublicIP: public, Status: "ok"},
				{Observer: "observer-b", PublicIP: public, Status: "ok"},
			},
		}},
	}
	inventory := addressinventory.New(f.pool)
	ticket, err := inventory.Begin(f.ctx, x.node)
	if err != nil || ticket <= 0 {
		t.Fatal("begin personal migration inventory")
	}
	snapshot.ObservedAt = nextSharedObservation(t, f, x.node, now)
	if saved, err := inventory.Save(f.ctx, x.node, ticket, snapshot, now); err != nil || !saved {
		t.Fatal("save personal migration inventory")
	}
	inventoryState, addresses, err := exitrights.AssessSnapshot(snapshot, now, addressinventory.MaxAge)
	if err != nil || inventoryState != exitrights.InventoryReady || len(addresses) != 1 ||
		addresses[0].State != exitrights.AddressConfirmed || addresses[0].ID != addressID || addresses[0].PublicIP != public {
		t.Fatal("personal migration inventory did not confirm A's address")
	}

	store := exitrights.NewStore(f.pool)
	request := personalLeaseRequest(x, productA, addresses[0], now, "xray")
	reserved, err := store.Reserve(f.ctx, request)
	if err != nil {
		t.Fatal("reserve personal migration address")
	}
	cleanupLease := func(l exitrights.Lease) {
		f.cleanup(func() {
			if _, err := f.pool.Exec(context.Background(), "DELETE FROM panel.exit_leases WHERE id=$1 AND operation_key=$2", l.ID, l.OperationKey); err != nil {
				t.Error("clean up personal migration lease")
			}
		})
	}
	cleanupLease(reserved)
	if reserved.State != exitrights.LeaseReserved || reserved.OperationKey != request.OperationKey ||
		reserved.UserID != x.userA.String() || reserved.Product != productA.String() ||
		reserved.CandidateID != addressID || reserved.PublicIP != public || !reserved.ExpiresAt.Equal(now.Add(request.TTL)) {
		t.Fatal("personal migration reserve returned unexpected rights or term")
	}

	retry := request
	retry.Now = now.Add(time.Second)
	replay, err := store.Reserve(f.ctx, retry)
	if err != nil || replay.ID != reserved.ID || replay.OperationKey != reserved.OperationKey ||
		replay.Version != reserved.Version || replay.State != reserved.State || !replay.ExpiresAt.Equal(reserved.ExpiresAt) {
		t.Fatal("personal migration replay changed the reserved lease or term")
	}
	foreign := retry
	foreign.OperationKey = uuid.NewString()
	foreign.Request.UserID = uuid.NewString()
	foreign.Candidate.OwnerID = foreign.Request.UserID
	collision, err := store.Reserve(f.ctx, foreign)
	if err == nil {
		cleanupLease(collision)
	}
	if !errors.Is(err, exitrights.ErrLeaseConflict) {
		t.Fatal("personal migration did not reject a second owner of the same IP")
	}

	active := activatePersonalLease(t, f.ctx, store, reserved, addresses[0], now)
	leaseID, err := uuid.Parse(active.ID)
	if err != nil || leaseID == uuid.Nil || active.ID != reserved.ID || active.OperationKey != reserved.OperationKey ||
		active.ExternalIP != public || !active.ExpiresAt.Equal(reserved.ExpiresAt) {
		t.Fatal("personal migration activation changed A's lease identity or term")
	}
	path := "/api/product-access/assignments/" + assignmentA.String() + "/personal-source"
	payload := map[string]any{
		"action": "attach", "expectedVersion": 1, "leaseId": active.ID, "leaseVersion": active.Version,
	}
	status, body := f.request(t, true, http.MethodPut, path, payload, f.origin)
	if status != http.StatusOK || len(body) != 2 || body["version"] != float64(2) || mapString(body, "status") != "queued" {
		t.Fatalf("attach personal migration lease: unexpected HTTP %d or assignment version", status)
	}
	status, body = f.request(t, true, http.MethodPut, path, payload, f.origin)
	if status != http.StatusConflict || mapString(body, "error") != "PRODUCT_ACCESS_CHANGED" {
		t.Fatalf("stale personal migration attach: HTTP %d", status)
	}

	var claims int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM panel.exit_leases
		WHERE operation_key=$1 OR operation_key=$2 OR (public_ip=$3::text::inet AND state<>'released')`,
		request.OperationKey, foreign.OperationKey, public).Scan(&claims); err != nil || claims != 1 {
		t.Fatal("personal migration replay left more than one address claim")
	}
	policy, err := productaccess.Load(f.ctx, f.pool)
	if err != nil {
		t.Fatal("read personal migration policy")
	}
	var assignment productaccess.Assignment
	for _, row := range policy.Assignments {
		if row.ID == assignmentA {
			assignment = row
			break
		}
	}
	if assignment.ID != assignmentA || assignment.ProductID != productA || assignment.UserID != x.userA ||
		assignment.SquadID != uuid.Nil || assignment.Denied || assignment.Revoked || assignment.Version != 2 ||
		assignment.LeaseID != leaseID || assignment.LeaseVersion != int64(active.Version) {
		t.Fatal("personal migration assignment did not retain A's exact lease")
	}
	resolved, err := app.ResolvePersonalXraySource(f.ctx, f.pool, x.userA, x.bindingA, x.node, snapshot, time.Now().UTC())
	if err != nil || resolved != netip.MustParseAddr(local) {
		t.Fatal("personal migration policy did not resolve A's confirmed local address")
	}

	status, catalog = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
	if status != http.StatusOK {
		t.Fatal("read personal migration operator view")
	}
	for _, row := range mapObjects(productAccessRoot(catalog), "assignments") {
		if mapString(row, "id") != assignmentA.String() {
			continue
		}
		if mapString(row, "userId") != x.userA.String() || mapString(row, "productId") != productA.String() ||
			row["version"] != float64(2) || row["denied"] != false || row["revoked"] != false || row["leaseVerified"] != true {
			t.Fatal("personal migration operator view did not verify A's lease")
		}
		return active
	}
	t.Fatal("personal migration assignment missing from the operator view")
	return exitrights.Lease{}
}
