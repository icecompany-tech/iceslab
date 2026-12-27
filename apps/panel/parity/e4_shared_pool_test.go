package parity_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestE4SharedPoolOperatorPostgres exercises the operator-only shared-pool
// contract against the real API stand.  It deliberately owns a fresh product
// inside the existing dedicated product-access database and never supplies a
// pool id, IP address, lease id, or ACL in a shared-pool request.
func TestE4SharedPoolOperatorPostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)
		f.login(t)

		productID := uuid.New()
		f.cleanup(func() {
			ctx := context.Background()
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
		})
		status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0,
			"bindingIds":      []string{fixture.bindingA.String()},
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("create shared-pool product: HTTP %d (%s)", status, responseError(body))
		}
		assignmentID := uuid.New()
		f.cleanup(func() {
			f.exec("DELETE FROM panel.product_access_assignments WHERE id=$1", assignmentID)
		})
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": 0,
			"productId":       productID.String(),
			"userId":          fixture.userA.String(),
			"denied":          false,
			"revoked":         false,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("grant shared-pool product to user A: HTTP %d (%s)", status, responseError(body))
		}

		addressIDs := seedSharedPoolInventory(t, f, fixture.node)
		path := "/api/product-access/products/" + productID.String() + "/shared-pool"

		t.Run("admin_session_and_same_origin", func(t *testing.T) {
			status, body := f.request(t, false, http.MethodGet, path, nil, f.origin)
			if status != http.StatusUnauthorized && status != http.StatusForbidden {
				t.Fatalf("anonymous shared-pool GET: HTTP %d (%s)", status, responseError(body))
			}
			status, body = f.request(t, true, http.MethodPut, path, map[string]any{
				"action": "configure", "expectedRevision": 0, "softLimit": 50, "hardLimit": 100,
				"candidates": []map[string]any{{"addressId": addressIDs[0].String(), "weight": 1}},
			}, "https://foreign.invalid")
			if status != http.StatusForbidden {
				t.Fatalf("foreign-origin shared-pool PUT: HTTP %d (%s)", status, responseError(body))
			}
		})

		status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("empty shared-pool GET: HTTP %d (%s)", status, responseError(body))
		}
		revision, candidates, assignments := assertSharedPoolView(t, body, productID, fixture.node, 0)
		if revision != 0 || len(candidates) != 0 || len(assignments) != 0 {
			t.Fatalf("new shared pool is not empty: revision=%d candidates=%d assignments=%d", revision, len(candidates), len(assignments))
		}

		beforeEndpoints := mustEndpoints(t, f, fixture.userA)
		configureCandidates := []map[string]any{
			{"addressId": addressIDs[0].String(), "weight": 1, "softLimit": 50, "hardLimit": 100},
			{"addressId": addressIDs[1].String(), "weight": 1, "softLimit": 50, "hardLimit": 100},
		}
		status, body = f.request(t, true, http.MethodPut, path, map[string]any{
			"action": "configure", "expectedRevision": 0, "softLimit": 50, "hardLimit": 100,
			"candidates": configureCandidates,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("configure shared pool: HTTP %d (%s)", status, responseError(body))
		}
		revision, candidates, assignments = assertSharedPoolView(t, body, productID, fixture.node, 0)
		if revision <= 0 || len(candidates) != 2 || len(assignments) != 0 {
			t.Fatalf("configured shared pool shape: revision=%d candidates=%d assignments=%d", revision, len(candidates), len(assignments))
		}
		for _, candidate := range candidates {
			if !mapBool(candidate, "healthy") || !mapBool(candidate, "confirmed") || mapInt64(candidate, "assigned") != 0 || mapInt64(candidate, "softLimit") != 50 || mapInt64(candidate, "hardLimit") != 100 {
				t.Fatalf("candidate was not healthy/confirmed with limits: %#v", candidate)
			}
		}
		configuredRevision := revision
		if !endpointContainsPort(beforeEndpoints, fixture.portA) {
			t.Fatal("shared-pool setup lost the existing subscription endpoint before reservation")
		}
		assertSubscriptionUnaffected(t, f, fixture.userA, fixture.portA)

		// A visible endpoint is not proof of a protocol grant. Exercise both
		// sides explicitly rather than relying on the legacy column default.
		f.exec(`UPDATE users SET enabled_protocols='["hysteria"]' WHERE id=$1`, fixture.userA)
		status, body = f.request(t, true, http.MethodPut, path, map[string]any{
			"action": "assign", "expectedRevision": configuredRevision, "userId": fixture.userA.String(), "squadId": fixture.group.String(),
		}, f.origin)
		if status != http.StatusForbidden {
			t.Fatalf("shared assignment without Xray permission: HTTP %d (%s)", status, responseError(body))
		}
		f.exec(`UPDATE users SET enabled_protocols='["xray"]' WHERE id=$1`, fixture.userA)
		checkSharedInventoryRace(t, f, fixture, path, productID, configuredRevision)
		status, body = f.request(t, true, http.MethodPut, path, map[string]any{
			"action": "assign", "expectedRevision": configuredRevision, "userId": fixture.userA.String(), "squadId": fixture.group.String(),
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("assign shared address: HTTP %d (%s)", status, responseError(body))
		}
		revision, candidates, assignments = assertSharedPoolView(t, body, productID, fixture.node, configuredRevision)
		if revision <= configuredRevision || len(assignments) != 1 {
			t.Fatalf("assignment was not durable: revision=%d assignments=%d", revision, len(assignments))
		}
		assignedAddress := mapString(assignments[0], "addressId")
		if mapString(assignments[0], "userId") != fixture.userA.String() || mapString(assignments[0], "squadId") != fixture.group.String() {
			t.Fatalf("assignment identity mismatch: %#v", assignments[0])
		}
		if assignedAddress != mapString(candidates[0], "addressId") && assignedAddress != mapString(candidates[1], "addressId") {
			t.Fatalf("assignment points outside returned candidates: %q", assignedAddress)
		}
		assignedRevision := revision
		assertSubscriptionUnaffected(t, f, fixture.userA, fixture.portA)

		status, body = f.request(t, true, http.MethodPut, path, map[string]any{
			"action": "assign", "expectedRevision": configuredRevision, "userId": fixture.userA.String(), "squadId": fixture.group.String(),
		}, f.origin)
		if status != http.StatusConflict || responseError(body) != "SHARED_POOL_CHANGED" {
			t.Fatalf("stale shared-pool PUT: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("shared-pool refresh after stale PUT: HTTP %d (%s)", status, responseError(body))
		}
		freshRevision, _, freshAssignments := assertSharedPoolView(t, body, productID, fixture.node, assignedRevision)
		if freshRevision != assignedRevision || len(freshAssignments) != 1 {
			t.Fatal("stale shared-pool PUT changed durable state")
		}

		status, body = f.request(t, true, http.MethodPut, path, map[string]any{
			"action": "revoke", "expectedRevision": assignedRevision, "userId": fixture.userA.String(),
		}, f.origin)
		if status != http.StatusForbidden {
			t.Fatalf("revoke without explicit product deny: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("shared-pool refresh after denied revoke: HTTP %d (%s)", status, responseError(body))
		}
		if revision, _, assignments := assertSharedPoolView(t, body, productID, fixture.node, assignedRevision); revision != assignedRevision || len(assignments) != 1 {
			t.Fatal("unauthorized revoke changed the shared slot")
		}

		status, current := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("read product assignment before shared revoke: HTTP %d (%s)", status, responseError(current))
		}
		assignmentVersion := productAccessAssignmentVersion(t, current, assignmentID)
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": assignmentVersion,
			"productId":       productID.String(),
			"userId":          fixture.userA.String(),
			"denied":          true,
			"revoked":         false,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("establish explicit product deny: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodGet, "/api/users/"+fixture.userA.String()+"/endpoints", nil, f.origin)
		if status != http.StatusOK || endpointContainsPort(body, fixture.portA) {
			t.Fatalf("explicit deny did not remove port %d before shared release: HTTP %d (%s)", fixture.portA, status, responseError(body))
		}

		status, body = f.request(t, true, http.MethodPut, path, map[string]any{
			"action": "revoke", "expectedRevision": assignedRevision, "userId": fixture.userA.String(),
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("revoke shared address: HTTP %d (%s)", status, responseError(body))
		}
		revision, candidates, assignments = assertSharedPoolView(t, body, productID, fixture.node, assignedRevision)
		if revision <= assignedRevision || len(assignments) != 0 {
			t.Fatalf("revoke did not clear only the shared assignment: revision=%d assignments=%d", revision, len(assignments))
		}
		for _, candidate := range candidates {
			if mapInt64(candidate, "assigned") != 0 {
				t.Fatal("revoked shared assignment remains attached to a candidate")
			}
		}
		status, body = f.request(t, true, http.MethodGet, "/api/users/"+fixture.userA.String()+"/endpoints", nil, f.origin)
		if status != http.StatusOK || endpointContainsPort(body, fixture.portA) {
			t.Fatalf("shared release changed denied endpoint state: HTTP %d (%s)", status, responseError(body))
		}

		f.exec("DELETE FROM hosts WHERE binding_id=$1", fixture.bindingA)
		status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("shared-pool GET after catalog removal: HTTP %d (%s)", status, responseError(body))
		}
		catalogRevision, staleCandidates, staleAssignments := assertSharedPoolView(t, body, productID, fixture.node, revision)
		if len(staleCandidates) != 2 || len(staleAssignments) != 0 {
			t.Fatalf("removed catalog did not retain the old shared catalog: candidates=%d assignments=%d", len(staleCandidates), len(staleAssignments))
		}
		for _, candidate := range staleCandidates {
			if mapBool(candidate, "healthy") && mapBool(candidate, "confirmed") {
				t.Fatal("removed catalog candidate was still reported healthy and confirmed")
			}
		}
		status, body = f.request(t, true, http.MethodPut, path, map[string]any{
			"action": "configure", "expectedRevision": catalogRevision, "softLimit": 50, "hardLimit": 100,
			"candidates": []map[string]any{},
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("clear stale shared catalog: HTTP %d (%s)", status, responseError(body))
		}
		clearedRevision, clearedCandidates, clearedAssignments := assertSharedPoolView(t, body, productID, fixture.node, catalogRevision)
		if clearedRevision <= catalogRevision || len(clearedCandidates) != 0 || len(clearedAssignments) != 0 {
			t.Fatalf("stale shared catalog was not cleared: revision=%d candidates=%d assignments=%d", clearedRevision, len(clearedCandidates), len(clearedAssignments))
		}
	})
}

// Hold the inventory writer until the real PUT has tentatively inserted its
// slot and is waiting on ReadLocked. Its preflight saw the previous version.
func checkSharedInventoryRace(t *testing.T, f productAccessOperator, fixture productAccessFixture, path string, product uuid.UUID, revision int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 7*time.Second)
	defer cancel()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := tx.Exec(ctx, "UPDATE panel.node_address_inventory SET expectation_version = expectation_version + 1 WHERE node_id=$1", fixture.node)
	if err != nil || tag.RowsAffected() != 1 {
		_ = tx.Rollback(f.ctx)
		t.Fatalf("hold inventory writer: %v", err)
	}
	committed := make(chan error, 1)
	go func() {
		defer func() { _ = tx.Rollback(f.ctx) }()
		for {
			var waiting bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND pid<>pg_backend_pid()
				AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting)
			if err != nil {
				committed <- err
				return
			}
			if waiting {
				committed <- tx.Commit(ctx)
				return
			}
			select {
			case <-ctx.Done():
				committed <- ctx.Err()
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	status, body := f.request(t, true, http.MethodPut, path, map[string]any{
		"action": "assign", "expectedRevision": revision, "userId": fixture.userA.String(), "squadId": fixture.group.String(),
	}, f.origin)
	if err := <-committed; err != nil {
		t.Fatalf("assignment did not wait for inventory change: %v", err)
	}
	if status != http.StatusConflict || responseError(body) != "SHARED_POOL_CHANGED" {
		t.Fatalf("inventory changed under assignment: HTTP %d (%s)", status, responseError(body))
	}
	status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read rolled back pool: HTTP %d", status)
	}
	fresh, _, slots := assertSharedPoolView(t, body, product, fixture.node, revision)
	if fresh != revision || len(slots) != 0 {
		t.Fatal("concurrent inventory change leaked a slot or advanced the pool")
	}
}

// A generation change must advance observed_at even if the VM clock
// corrects backwards between synthetic samples. Read the real previous
// timestamp after Begin and keep every new sample inside the freshness window.
func nextSharedObservation(t *testing.T, f productAccessOperator, node uuid.UUID, now time.Time) string {
	t.Helper()
	var previous time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(observed_at, 'epoch'::timestamptz) FROM panel.node_address_inventory WHERE node_id=$1`, node).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	next := now.UTC().Add(-20 * time.Second)
	if next.Before(previous.Add(time.Millisecond)) {
		next = previous.UTC().Add(time.Millisecond)
	}
	if next.After(now) {
		t.Fatal("fixture clock moved behind prior snapshot")
	}
	return next.Format(time.RFC3339Nano)
}

func seedSharedPoolInventory(t *testing.T, f productAccessOperator, node uuid.UUID) [2]uuid.UUID {
	t.Helper()
	now := time.Now().UTC()
	ids := [2]uuid.UUID{
		exitrights.StableAddressID(node, "eth0", "10.77.0.11"),
		exitrights.StableAddressID(node, "eth1", "10.77.0.12"),
	}
	store := addressinventory.New(f.pool)
	ticket, err := store.Begin(f.ctx, node)
	if err != nil || ticket <= 0 {
		t.Fatalf("begin shared address inventory: ticket=%d err=%v", ticket, err)
	}
	snapshot := wire.AddressSnapshot{
		Schema: 1, NodeID: node.String(), Generation: uuid.NewString(), Revision: "1", ObservedAt: nextSharedObservation(t, f, node, now),
		Addresses: []wire.AddressObservation{
			{ID: ids[0].String(), Interface: "eth0", LocalIP: "10.77.0.11", PrefixLength: 24, Up: true, Kind: "host", Observations: []wire.AddressProbe{{Observer: "observer-a", PublicIP: "1.1.1.1", Status: "ok"}, {Observer: "observer-b", PublicIP: "1.1.1.1", Status: "ok"}}},
			{ID: ids[1].String(), Interface: "eth1", LocalIP: "10.77.0.12", PrefixLength: 24, Up: true, Kind: "host", Observations: []wire.AddressProbe{{Observer: "observer-a", PublicIP: "8.8.8.8", Status: "ok"}, {Observer: "observer-b", PublicIP: "8.8.8.8", Status: "ok"}}},
		},
		Routes: []wire.AddressRoute{},
	}
	if saved, err := store.Save(f.ctx, node, ticket, snapshot, now); err != nil || !saved {
		t.Fatalf("save shared address inventory: saved=%v err=%v", saved, err)
	}
	f.cleanup(func() {
		f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", node)
	})
	return ids
}

func assertSharedPoolView(t *testing.T, body map[string]any, product, node uuid.UUID, minimumRevision int64) (int64, []map[string]any, []map[string]any) {
	t.Helper()
	root := productAccessRoot(body)
	want := map[string]bool{"productId": true, "nodeId": true, "revision": true, "candidates": true, "assignments": true}
	for key := range root {
		if !want[key] {
			t.Fatalf("shared-pool response leaks or adds field %q", key)
		}
	}
	if mapString(root, "productId") != product.String() || mapString(root, "nodeId") != node.String() {
		t.Fatalf("shared-pool identity mismatch: %#v", root)
	}
	revision := mapInt64(root, "revision")
	if revision < minimumRevision {
		t.Fatalf("shared-pool revision regressed: got %d below %d", revision, minimumRevision)
	}
	candidates := mapObjects(root, "candidates")
	assignments := mapObjects(root, "assignments")
	for _, candidate := range candidates {
		assertExactKeys(t, candidate, "addressId", "weight", "softLimit", "hardLimit", "healthy", "confirmed", "assigned")
		if _, err := uuid.Parse(mapString(candidate, "addressId")); err != nil || mapInt64(candidate, "weight") < 1 || mapInt64(candidate, "softLimit") < 1 || mapInt64(candidate, "hardLimit") < mapInt64(candidate, "softLimit") {
			t.Fatalf("invalid shared candidate: %#v", candidate)
		}
	}
	for _, assignment := range assignments {
		assertExactKeys(t, assignment, "userId", "squadId", "addressId")
		for _, key := range []string{"userId", "squadId", "addressId"} {
			if _, err := uuid.Parse(mapString(assignment, key)); err != nil {
				t.Fatalf("invalid shared assignment %q: %#v", key, assignment)
			}
		}
	}
	return revision, candidates, assignments
}

func assertExactKeys(t *testing.T, object map[string]any, keys ...string) {
	t.Helper()
	want := make(map[string]bool, len(keys))
	for _, key := range keys {
		want[key] = true
	}
	if len(object) != len(want) {
		t.Fatalf("unexpected object shape: %#v", object)
	}
	for key := range object {
		if !want[key] {
			t.Fatalf("unexpected shared-pool field %q", key)
		}
	}
}

func mustEndpoints(t *testing.T, f productAccessOperator, user uuid.UUID) map[string]any {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String()+"/endpoints", nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("subscription endpoint read: HTTP %d (%s)", status, responseError(body))
	}
	return body
}

func assertSubscriptionUnaffected(t *testing.T, f productAccessOperator, user uuid.UUID, port int) {
	t.Helper()
	body := mustEndpoints(t, f, user)
	if !endpointContainsPort(body, port) {
		t.Fatalf("shared-pool mutation changed the existing subscription endpoint %d", port)
	}
}
