package parity_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// The exact same candidate is refused during withdrawal and available only
// after release. Keep its inventory and retirement generation unchanged.
func checkDedicatedResale(t *testing.T, f productAccessOperator, x productAccessFixture, node, assignment uuid.UUID, replay *dedicatedReplay) {
	t.Helper()
	next := dedicatedInheritanceRequest(node, x.userB, time.Now().UTC())
	next.OperationKey = "t09l-resale-" + uuid.NewString()
	f.cleanup(func() { f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", next.OperationKey) })

	assertOccupation := func(leases, locks, claims int64) {
		t.Helper()
		status, body := f.request(t, true, http.MethodGet, "/api/product-access/dedicated-nodes/"+node.String()+"/preview", nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("resale preview: HTTP %d", status)
		}
		assertDedicatedInventoryView(t, productAccessRoot(body), "ready", 1, 0, 0, leases, 0, 0)
		var gotLocks, gotClaims int64
		if err := f.pool.QueryRow(f.ctx, `SELECT
            (SELECT count(*) FROM panel.exit_lease_node_locks n WHERE n.lease_id=a.lease_id AND n.dedicated AND n.node_id=$2),
            (SELECT count(*) FROM panel.exit_lease_address_claims c WHERE c.lease_id=a.lease_id)
            FROM panel.product_access_assignments a WHERE a.id=$1`, assignment, node.String()).Scan(&gotLocks, &gotClaims); err != nil || gotLocks != locks || gotClaims != claims {
			t.Fatal("dedicated node and address ownership disagree with the release phase")
		}
	}
	assertOccupation(1, 1, 1)
	if _, err := exitrights.NewStore(f.pool).ReserveDedicated(f.ctx, next); !errors.Is(err, exitrights.ErrLeaseConflict) {
		t.Fatal("resale must conflict during withdrawal")
	}
	checkDedicatedOperatorCleanup(t, f, x, assignment)
	assertOccupation(0, 0, 0)
	assertDedicatedOperatorAssignment(t, f, assignment, 3, false)
	// Check the gap with no owner before asking for a new reservation.
	restricted := map[uuid.UUID][]uuid.UUID{x.userA: {x.bindingB}, x.userB: {x.bindingB}}
	assertProductAccessScopes(t, f, x, restricted)
	replay.capture(t, f, x, "released")
	replacement, err := exitrights.NewStore(f.pool).ReserveDedicated(f.ctx, next)
	if err != nil || replacement.State != exitrights.LeaseReserved || replacement.UserID != x.userB.String() || replacement.PublicIP != "208.67.221.240" {
		t.Fatal("released node could not be reserved by its next owner")
	}
	assertOccupation(1, 0, 0)
	// A new sale does not grant a route or change the old public subscription.
	assertProductAccessScopes(t, f, x, restricted)
	replay.capture(t, f, x, "resold")
}
