package parity_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// checkDedicatedRecovery exercises recovery when a dedicated reservation on a
// different node claims the public address of an existing shared candidate.
// The caller owns the stand and authentication; this helper owns its product
// and fixture rows.
func checkDedicatedRecovery(t *testing.T, f productAccessOperator) {
	x := seedProductAccessFixture(t, f)
	moveE4BindingBToSeparateNode(t, f, x)
	f.exec(`UPDATE users SET enabled_protocols='["xray"]' WHERE id=$1`, x.userA)
	f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", x.node)
	f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
	f.exec(`UPDATE profiles p SET config=$1::jsonb
		FROM profile_node_bindings b WHERE p.id=b.profile_id AND b.id = ANY($2::uuid[])`,
		`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
		[]uuid.UUID{x.bindingA, x.bindingB})
	f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true,"sharedSourceV1":true}`, x.node)
	dir := recoveryRelay(t, f, x)
	productID, assignmentID := uuid.New(), uuid.New()
	f.cleanup(func() {
		f.exec("DELETE FROM panel.shared_exit_pools WHERE pool_id=$1", exitrights.SharedXrayPoolID(productID))
		f.exec("DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
		f.exec("DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
		f.exec("DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
	})

	status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
		"expectedVersion": 0, "bindingIds": []string{x.bindingA.String()},
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("create dedicated-recovery product: HTTP %d (%s)", status, responseError(body))
	}
	status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
		"expectedVersion": 0, "productId": productID.String(), "userId": x.userA.String(), "denied": false, "revoked": false,
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("grant dedicated-recovery product: HTTP %d (%s)", status, responseError(body))
	}

	addressIDs := [2]uuid.UUID{
		exitrights.StableAddressID(x.node, "eth0", "10.77.0.11"),
		exitrights.StableAddressID(x.node, "eth1", "10.77.0.12"),
	}
	saveBatchRecoveryInventory(t, f, x.node, []batchRecoveryAddress{
		{ID: addressIDs[0], LocalIP: "10.77.0.11", Interface: "eth0", PublicIP: "208.67.218.10"},
		{ID: addressIDs[1], LocalIP: "10.77.0.12", Interface: "eth1", PublicIP: "208.67.218.11"},
	})
	f.cleanup(func() { f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", x.node) })
	poolPath := "/api/product-access/products/" + productID.String() + "/shared-pool"
	status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
		"action": "configure", "expectedRevision": 0, "softLimit": 50, "hardLimit": 100,
		"candidates": []map[string]any{{"addressId": addressIDs[0].String(), "weight": 1}},
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("configure initial shared candidate: HTTP %d (%s)", status, responseError(body))
	}
	revision, _, assignments := assertSharedPoolView(t, body, productID, x.node, 0)
	if len(assignments) != 0 {
		t.Fatal("initial shared pool unexpectedly had assignments")
	}
	status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
		"action": "assign", "expectedRevision": revision, "userId": x.userA.String(), "squadId": x.group.String(),
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("assign shared recovery source: HTTP %d (%s)", status, responseError(body))
	}
	revision, _, assignments = assertSharedPoolView(t, body, productID, x.node, revision)
	if len(assignments) != 1 || mapString(assignments[0], "userId") != x.userA.String() || mapString(assignments[0], "addressId") != addressIDs[0].String() {
		t.Fatal("shared recovery source assignment mismatch")
	}
	status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
		"action": "attachShared", "expectedVersion": 1, "expectedRevision": revision, "addressId": addressIDs[0].String(),
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("attach shared source before dedicated conflict: HTTP %d (%s)", status, responseError(body))
	}
	checkRecoveryPublication(t, f, x, false)
	var remote app.PersonalSourceAgent
	if dir != "" {
		remote = startE4DeliveryBridge(t, f, x, dir)
	}
	first := &recoveryAgent{remote: remote}
	if err := app.ReconcilePersonalSources(f.ctx, f.pool, first); err != nil {
		t.Fatalf("first shared-source ACK before dedicated conflict: %v", err)
	}
	if len(first.grants) != 1 {
		t.Fatalf("first shared-source ACK grants=%d", len(first.grants))
	}
	assertPersonalDeliveryCommand(t, first.grants[0], x, "10.77.0.11")
	assertSharedDeliveryStatus(t, f, assignmentID, true)

	original := checkRecoveryPublication(t, f, x, true)
	recoveryProfile(t, dir, original)
	dedicatedNode := uuid.New()
	owner := uuid.New()
	dedicatedFirst := batchRecoveryAddress{
		ID: exitrights.StableAddressID(dedicatedNode, "eth0", "10.78.0.11"), LocalIP: "10.78.0.11", Interface: "eth0", PublicIP: "208.67.220.220",
	}
	dedicatedConflict := batchRecoveryAddress{
		ID: exitrights.StableAddressID(dedicatedNode, "eth1", "10.78.0.12"), LocalIP: "10.78.0.12", Interface: "eth1", PublicIP: "208.67.218.10",
	}
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,'t09g-dedicated-node','127.0.0.1:41109','online',decode('00','hex'),now())`, dedicatedNode)
	dedicatedInput := dedicatedInheritanceRequest(dedicatedNode, owner, time.Now().UTC())
	dedicatedInput.OperationKey = "t09g-dedicated-" + uuid.NewString()
	f.cleanup(func() {
		f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", dedicatedInput.OperationKey)
		f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", dedicatedNode)
		f.exec("DELETE FROM nodes WHERE id=$1", dedicatedNode)
	})
	saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{dedicatedFirst})
	seedDedicatedRetirement(t, f, dedicatedNode)
	dedicatedLease, err := exitrights.NewStore(f.pool).ReserveDedicated(f.ctx, dedicatedInput)
	if err != nil || dedicatedLease.State != exitrights.LeaseReserved {
		t.Fatalf("reserve dedicated recovery source: state=%s err=%v", dedicatedLease.State, err)
	}

	// The dedicated node now advertises the public IP of the live shared
	// candidate. Keep the shared address confirmed; the conflict is distinct
	// from inventory loss and must be visible as such to the operator.
	saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{dedicatedFirst, dedicatedConflict})
	assertSharedDeliveryStatus(t, f, assignmentID, false)
	removed := &recoveryAgent{remote: remote}
	checkRecoveryWithdrawal(t, f, x, removed)
	if removed.removals[0].revision <= first.grants[0].Revision {
		t.Fatal("stale isolation revision")
	}
	recoveryStep(t, dir, "isolated", "isolated.checked")
	checkRecoveryPublication(t, f, x, false)
	status, body = f.request(t, true, http.MethodGet, poolPath, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read shared pool with dedicated conflict: HTTP %d (%s)", status, responseError(body))
	}
	assertDedicatedRecoveryView(t, body, productID, x.node, revision, addressIDs[:1], false)
	status, body = f.request(t, true, http.MethodGet, poolPath+"/availability", nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read shared-pool availability with dedicated conflict: HTTP %d (%s)", status, responseError(body))
	}
	assertDedicatedRecoveryView(t, body, productID, x.node, revision, addressIDs[:1], true)

	// Reconfiguration must retain the occupied address while adding a healthy
	// second candidate, even though the first one is now unusable for recovery.
	status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
		"action": "configure", "expectedRevision": revision, "softLimit": 50, "hardLimit": 100,
		"candidates": []map[string]any{{"addressId": addressIDs[0].String(), "weight": 1}, {"addressId": addressIDs[1].String(), "weight": 1}},
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("configure shared pool around dedicated conflict: HTTP %d (%s)", status, responseError(body))
	}
	assertDedicatedRecoveryView(t, body, productID, x.node, revision+1, addressIDs[:], false)
	revision = mapInt64(productAccessRoot(body), "revision")
	assignments = mapObjects(productAccessRoot(body), "assignments")
	if len(assignments) != 1 || mapString(assignments[0], "userId") != x.userA.String() || mapString(assignments[0], "addressId") != addressIDs[0].String() {
		t.Fatal("configure moved the occupied shared assignment")
	}

	status, body = f.request(t, true, http.MethodGet, poolPath+"/availability", nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("availability after adding the spare: HTTP %d", status)
	}
	assertDedicatedRecoveryView(t, body, productID, x.node, revision, addressIDs[:], true)
	recoveryPath := poolPath + "/recovery"
	status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
		"action": "preview", "expectedRevision": revision, "failedAddressId": addressIDs[0].String(),
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("preview dedicated-conflict recovery: HTTP %d (%s)", status, responseError(body))
	}
	assertRecoveryPlan(t, body, revision, x.userA, addressIDs[0].String(), addressIDs[1].String())
	digest := mapString(body, "digest")
	status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
		"action": "commit", "expectedRevision": revision, "failedAddressId": addressIDs[0].String(), "digest": digest, "batchSize": 1,
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("commit dedicated-conflict recovery: HTTP %d (%s)", status, responseError(body))
	}
	revision = assertRecoveryPlan(t, body, revision, x.userA, addressIDs[0].String(), addressIDs[1].String())
	assertSharedDeliveryStatus(t, f, assignmentID, false)
	checkRecoveryPublication(t, f, x, false)
	second := &recoveryAgent{remote: remote}
	if err := app.ReconcilePersonalSources(f.ctx, f.pool, second); err != nil {
		t.Fatalf("second shared-source ACK after dedicated recovery: %v", err)
	}
	if len(second.grants) != 1 {
		t.Fatalf("second shared-source ACK grants=%d", len(second.grants))
	}
	assertPersonalDeliveryCommand(t, second.grants[0], x, "10.77.0.12")
	assertSharedDeliveryStatus(t, f, assignmentID, true)
	if second.grants[0].Revision <= removed.removals[0].revision || second.grants[0].LeaseID == first.grants[0].LeaseID || second.grants[0].XrayUUID != first.grants[0].XrayUUID {
		t.Fatal("wrong ticket, revision or credential on replacement")
	}
	if current := checkRecoveryPublication(t, f, x, true); current != original {
		t.Fatal("public profile changed during source recovery")
	}
	recoveryStep(t, dir, "recovered", "recovered.checked")
	status, body = f.request(t, true, http.MethodGet, poolPath, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read shared pool after dedicated recovery: HTTP %d (%s)", status, responseError(body))
	}
	assertDedicatedRecoveryView(t, body, productID, x.node, revision, addressIDs[:], false)
	assignments = mapObjects(productAccessRoot(body), "assignments")
	if len(assignments) != 1 || mapString(assignments[0], "userId") != x.userA.String() || mapString(assignments[0], "addressId") != addressIDs[1].String() {
		t.Fatal("dedicated-conflict recovery changed the wrong assignment")
	}

	status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
		"action": "preview", "expectedRevision": revision, "failedAddressId": addressIDs[1].String(),
	}, f.origin)
	if status != http.StatusConflict {
		t.Fatalf("healthy non-conflict recovery preview: HTTP %d (%s), want 409", status, responseError(body))
	}
	status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
		"action": "revoke", "expectedVersion": 3,
	}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" {
		t.Fatalf("revoke recovered source: HTTP %d", status)
	}
	final := &recoveryAgent{remote: remote}
	checkRecoveryWithdrawal(t, f, x, final)
	if final.removals[0].revision <= second.grants[0].Revision {
		t.Fatal("stale final withdrawal revision")
	}
	recoveryStep(t, dir, "revoked", "done")
	checkRecoveryPublication(t, f, x, false)
	status, _ = f.request(t, true, http.MethodPut, poolPath, map[string]any{
		"action": "revoke", "expectedRevision": revision, "userId": x.userA.String(),
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("release recovered slot: HTTP %d", status)
	}
}

func checkRecoveryWithdrawal(t *testing.T, f productAccessOperator, x productAccessFixture, agent *recoveryAgent) {
	t.Helper()
	err := app.ReconcilePersonalSources(f.ctx, f.pool, agent)
	if err != nil || len(agent.grants) != 0 || len(agent.removals) != 1 || agent.removals[0].userID != x.userA.String() || agent.removals[0].nodeID != x.node {
		t.Fatalf("expected scoped withdrawal, removed=%d grants=%d workerOK=%t", len(agent.removals), len(agent.grants), err == nil)
	}
}

func checkRecoveryPublication(t *testing.T, f productAccessOperator, x productAccessFixture, active bool) string {
	t.Helper()
	// Rotate only the synthetic URL to rule out a response from the previous snapshot.
	var token string
	if err := f.pool.QueryRow(f.ctx, "UPDATE users SET subscription_token=gen_random_uuid()::text, updated_at=now() WHERE id=$1 RETURNING subscription_token", x.userA).Scan(&token); err != nil || token == "" {
		t.Fatal("rotate synthetic subscription marker")
	}
	raw := awaitRawSubscription(t, f, token, func(body string) bool { return rawHasVLESSPort(body, "444") })
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		u, err := url.Parse(strings.TrimSpace(line))
		if err != nil || u.Scheme != "vless" || u.User == nil || u.User.Username() != x.userA.String() || u.Hostname() != "127.0.0.1" ||
			(u.Port() != "443" && u.Port() != "444") || seen[u.Port()] || u.Query().Get("type") != "raw" || u.Query().Get("security") != "none" || u.Query().Get("flow") != "" {
			t.Fatal("unexpected credential, endpoint or transport in recovery subscription")
		}
		seen[u.Port()] = true
	}
	if !seen["444"] || seen["443"] != active {
		t.Fatalf("incorrect recovery subscription scope, shared=%t independent=%t", seen["443"], seen["444"])
	}
	if active {
		return assertPublicRawVLESSBody(t, raw, x.userA, x.bindingA)
	}
	return ""
}

func assertDedicatedRecoveryView(t *testing.T, body map[string]any, product, node uuid.UUID, revision int64, ids []uuid.UUID, availability bool) {
	t.Helper()
	root := productAccessRoot(body)
	assertExactKeys(t, root, "productId", "nodeId", "revision", "candidates", "assignments")
	rows := mapObjects(root, "candidates")
	if mapString(root, "productId") != product.String() || mapString(root, "nodeId") != node.String() || mapInt64(root, "revision") != revision || len(rows) != len(ids) {
		t.Fatal("unexpected recovery pool, revision or number of candidates")
	}
	seen := map[string]bool{}
	for _, c := range rows {
		id := mapString(c, "addressId")
		conflict := id == ids[0].String()
		if seen[id] || !conflict && (len(ids) != 2 || id != ids[1].String()) {
			t.Fatal("duplicate or unexpected candidate in the shared pool")
		}
		seen[id] = true
		keys := []string{"addressId", "weight", "softLimit", "hardLimit", "healthy", "confirmed", "assigned"}
		if availability && conflict {
			keys = append(keys, "dedicatedConflict")
			if !mapBool(c, "dedicatedConflict") {
				t.Fatal("missing dedicated conflict")
			}
		}
		assertExactKeys(t, c, keys...)
		if mapBool(c, "healthy") == conflict || !mapBool(c, "confirmed") {
			t.Fatal("unexpected eligibility of a confirmed shared candidate")
		}
	}
}
