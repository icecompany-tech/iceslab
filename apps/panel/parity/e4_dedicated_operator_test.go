package parity_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

func TestE4DedicatedOperatorPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		var replay dedicatedReplay
		// Use unprivileged ports for the optional isolated Xray replay.
		x.portA, x.portB = 24443, 24444
		f.exec("UPDATE profile_node_bindings SET port=$2 WHERE id=$1", x.bindingA, x.portA)
		f.exec("UPDATE profile_node_bindings SET port=$2 WHERE id=$1", x.bindingB, x.portB)
		// Both client bindings share the entry. The exclusive exit is a
		// separate node. Check the exact per-binding roster on the entry.
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", x.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
		f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE p.id=b.profile_id AND b.id = ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
			[]uuid.UUID{x.bindingA, x.bindingB})
		f.login(t)
		f.exec(`UPDATE users SET enabled_protocols='["xray"]' WHERE id IN ($1,$2)`, x.userA, x.userB)

		productID, assignmentID := uuid.New(), uuid.New()
		dedicatedNode := uuid.New()
		operationNodeAddress := "127.0.0.1:41116"
		f.cleanup(func() {
			f.exec("DELETE FROM panel.product_access_assignments WHERE id=$1", assignmentID)
			f.exec("DELETE FROM panel.exit_leases WHERE user_id=$1 AND product=$2 AND node_id=$3", x.userA.String(), productID.String(), dedicatedNode.String())
			f.exec("DELETE FROM panel.inbound_retirements WHERE node_id=$1", dedicatedNode)
			f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", dedicatedNode)
			f.exec("DELETE FROM nodes WHERE id=$1", dedicatedNode)
			f.exec("DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
			f.exec("DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
		})
		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,'t09l-dedicated-operator',$2,'online',decode('00','hex'),now())`, dedicatedNode, operationNodeAddress)
		saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{{
			ID: exitrights.StableAddressID(dedicatedNode, "eth0", "10.91.0.11"), LocalIP: "10.91.0.11", Interface: "eth0", PublicIP: "208.67.221.240",
		}})

		status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0, "bindingIds": []string{x.bindingA.String()},
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("create dedicated operator product: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": 0, "productId": productID.String(), "userId": x.userA.String(), "denied": false, "revoked": false,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("create dedicated operator assignment: HTTP %d (%s)", status, responseError(body))
		}
		assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{
			x.userA: {x.bindingA, x.bindingB}, x.userB: {x.bindingB},
		})
		replay.capture(t, f, x, "initial")

		path := "/api/product-access/assignments/" + assignmentID.String() + "/dedicated-node"
		reserve := map[string]any{
			"action": "reserve", "expectedVersion": 1, "expectedProductVersion": 1,
			"nodeId": dedicatedNode.String(), "ttlSeconds": 3600, "quarantineSeconds": 1,
		}
		status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("read unassigned dedicated operator state: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorRead(t, body, 1, 0, "unassigned")
		status, body = f.request(t, false, http.MethodPut, path, reserve, f.origin)
		if status != http.StatusUnauthorized {
			t.Fatalf("anonymous dedicated reserve: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodPut, path, reserve, "https://foreign.invalid")
		if status != http.StatusForbidden {
			t.Fatalf("foreign-origin dedicated reserve: HTTP %d (%s)", status, responseError(body))
		}
		extra := map[string]any{}
		for key, value := range reserve {
			extra[key] = value
		}
		extra["extra"] = true
		status, body = f.request(t, true, http.MethodPut, path, extra, f.origin)
		if status != http.StatusBadRequest {
			t.Fatalf("extra dedicated reserve field: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodPut, path, reserve, f.origin)
		if status != http.StatusConflict {
			t.Fatalf("dedicated reserve without retirement receipt: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorLeaseCount(t, f, x.userA, productID, dedicatedNode, 0, "")

		seedDedicatedRetirement(t, f, dedicatedNode)
		// The tentative lease, assignment, and any queued work must roll
		// back together when the subscriber cannot use the requested entry.
		jobs := riverJobMaxID(t, f.pool)
		refuse := func(reason string) {
			t.Helper()
			code, _ := f.request(t, true, http.MethodPut, path, reserve, f.origin)
			if code != http.StatusConflict {
				t.Fatalf("dedicated reservation %s: HTTP %d", reason, code)
			}
			assertDedicatedOperatorLeaseCount(t, f, x.userA, productID, dedicatedNode, 0, "")
			if riverJobMaxID(t, f.pool) != jobs {
				t.Fatal("denied dedicated reservation enqueued work")
			}
			code, state := f.request(t, true, http.MethodGet, path, nil, f.origin)
			if code != http.StatusOK {
				t.Fatal("read after denied dedicated reservation")
			}
			assertDedicatedOperatorRead(t, state, 1, 0, "unassigned")
		}
		reserve["expectedVersion"] = 2
		refuse("stale assignment")
		reserve["expectedVersion"] = 1
		reserve["expectedProductVersion"] = 2
		refuse("stale product")
		reserve["expectedProductVersion"] = 1
		f.exec("UPDATE users SET expire_at=now()+interval '2 minutes' WHERE id=$1", x.userA)
		refuse("term exceeds subscriber expiry")
		f.exec(`UPDATE users SET expire_at=NULL,enabled_protocols='["hysteria"]' WHERE id=$1`, x.userA)
		refuse("disabled Xray")
		f.exec(`UPDATE users SET enabled_protocols='["xray"]', sub_revoked_at=now() WHERE id=$1`, x.userA)
		refuse("revoked subscription")
		f.exec("UPDATE users SET sub_revoked_at=NULL WHERE id=$1", x.userA)
		checkDedicatedMembershipRace(t, f, x, path, reserve)
		assertDedicatedOperatorLeaseCount(t, f, x.userA, productID, dedicatedNode, 0, "")
		assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{
			x.userA: {x.bindingA, x.bindingB}, x.userB: {x.bindingB},
		})
		assertDedicatedOperatorEvents(t, f, assignmentID, 0)
		checkDedicatedAuditRollback(t, f, path, reserve)
		assertDedicatedOperatorLeaseCount(t, f, x.userA, productID, dedicatedNode, 0, "")
		assertDedicatedOperatorEvents(t, f, assignmentID, 0)
		status, body = f.request(t, true, http.MethodPut, path, reserve, f.origin)
		if status != http.StatusOK {
			t.Fatalf("dedicated reserve: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorReply(t, body, 2, "reserved")
		assertDedicatedOperatorLeaseCount(t, f, x.userA, productID, dedicatedNode, 1, "reserved")
		assertDedicatedOperatorAssignment(t, f, assignmentID, 2, false)
		status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("read reserved dedicated operator state: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorRead(t, body, 2, 1, "reserved")
		assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{
			x.userA: {x.bindingB}, x.userB: {x.bindingB},
		})
		replay.capture(t, f, x, "reserved")

		status, body = f.request(t, true, http.MethodPut, path, reserve, f.origin)
		if status != http.StatusConflict {
			t.Fatalf("stale dedicated reserve replay: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorLeaseCount(t, f, x.userA, productID, dedicatedNode, 1, "reserved")
		assertDedicatedOperatorAssignment(t, f, assignmentID, 2, false)
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
			"action": "revoke", "expectedVersion": 2,
		}, f.origin)
		if status != http.StatusConflict {
			t.Fatalf("legacy personal-source revoke crossed dedicated reservation: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorLeaseCount(t, f, x.userA, productID, dedicatedNode, 1, "reserved")
		assertDedicatedOperatorAssignment(t, f, assignmentID, 2, false)

		assertDedicatedOperatorEvents(t, f, assignmentID, 1)
		checkDedicatedOperatorProgress(t, f, assignmentID)
		// River has started withdrawal. No operator has confirmed it.
		// Neither the old URL nor the roster may fall back to Direct.
		assertDedicatedOperatorAssignment(t, f, assignmentID, 2, false)
		assertDedicatedOperatorEvents(t, f, assignmentID, 1)
		assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{
			x.userA: {x.bindingB}, x.userB: {x.bindingB},
		})
		replay.capture(t, f, x, "expired")
		revoke := map[string]any{"action": "revoke", "expectedVersion": 2, "expectedLeaseVersion": 1}
		status, _ = f.request(t, true, http.MethodPut, path, revoke, f.origin)
		if status != http.StatusConflict {
			t.Fatalf("dedicated revoke with stale lease version: HTTP %d", status)
		}
		assertDedicatedOperatorAssignment(t, f, assignmentID, 2, false)
		revoke["expectedLeaseVersion"] = 2
		checkDedicatedAuditRollback(t, f, path, revoke)
		assertDedicatedOperatorEvents(t, f, assignmentID, 1)
		assertDedicatedOperatorAssignment(t, f, assignmentID, 2, false)
		f.exec("UPDATE users SET deleted_at=now() WHERE id=$1", x.userA)
		status, body = f.request(t, true, http.MethodPut, path, revoke, f.origin)
		f.exec("UPDATE users SET deleted_at=NULL WHERE id=$1", x.userA)
		if status != http.StatusOK {
			t.Fatalf("dedicated revoke: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorReply(t, body, 3, "withdrawing")
		assertDedicatedOperatorLeaseCount(t, f, x.userA, productID, dedicatedNode, 1, "withdrawing")
		assertDedicatedOperatorAssignment(t, f, assignmentID, 3, false)
		assertDedicatedWithdrawnRevision(t, f, assignmentID)
		status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("read withdrawing dedicated operator state: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorRead(t, body, 3, 2, "withdrawing")
		assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{
			x.userA: {x.bindingB}, x.userB: {x.bindingB},
		})
		replay.capture(t, f, x, "withdrawing")
		assertDedicatedOperatorEvents(t, f, assignmentID, 2)
		checkDedicatedResale(t, f, x, dedicatedNode, assignmentID, &replay)
		replay.finish(t, x)
	})
}

func assertDedicatedOperatorRead(t *testing.T, body map[string]any, version, leaseVersion int64, state string) {
	t.Helper()
	if len(body) != 3 || body["leaseVersion"] == nil || mapInt64(body, "leaseVersion") != leaseVersion || mapInt64(body, "version") != version || mapString(body, "status") != state {
		t.Fatal("dedicated read did not report the exact assignment and lease versions")
	}
}

func assertDedicatedOperatorReply(t *testing.T, body map[string]any, version int64, state string) {
	t.Helper()
	if len(body) != 2 || mapInt64(body, "version") != version || mapString(body, "status") != state {
		t.Fatalf("dedicated operator reply did not match the exact version and state")
	}
}

func assertDedicatedOperatorLeaseCount(t *testing.T, f productAccessOperator, user, product, node uuid.UUID, want int, state string) {
	t.Helper()
	var got int
	var gotState string
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*), COALESCE(max(state),'')
FROM panel.exit_leases WHERE user_id=$1 AND product=$2 AND node_id=$3 AND resource_scope='dedicated_node'`, user.String(), product.String(), node.String()).Scan(&got, &gotState); err != nil {
		t.Fatal("read dedicated operator lease count")
	}
	if got != want || gotState != state {
		t.Fatalf("dedicated operator lease count/state mismatch")
	}
}

func assertDedicatedOperatorAssignment(t *testing.T, f productAccessOperator, assignment uuid.UUID, version int64, wantVerified bool) {
	t.Helper()
	for _, availability := range []bool{false, true} {
		path := "/api/product-access"
		if availability {
			path += "/availability"
		}
		status, body := f.request(t, true, http.MethodGet, path, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("read dedicated operator assignment: HTTP %d (%s)", status, responseError(body))
		}
		found := false
		for _, row := range mapObjects(productAccessRoot(body), "assignments") {
			if mapString(row, "id") != assignment.String() {
				continue
			}
			_, shared := row["sharedSource"]
			flag, dedicated := row["dedicatedSource"]
			if found || shared || dedicated != availability || (availability && (flag != true || len(row) != 8)) || (!availability && len(row) != 7) {
				t.Fatal("dedicated marker missing, ambiguous or exposed on legacy route")
			}
			verified, present := row["leaseVerified"].(bool)
			if !present || mapInt64(row, "version") != version || verified != wantVerified {
				t.Fatal("dedicated operator assignment state mismatch")
			}
			found = true
		}
		if !found {
			t.Fatal("dedicated operator assignment missing")
		}
	}
}
