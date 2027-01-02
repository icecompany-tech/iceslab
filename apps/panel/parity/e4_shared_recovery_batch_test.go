package parity_test

import (
	"context"
	"net/http"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestE4SharedRecoveryBatchPostgres exercises two reviewed one-slot batches.
// Two users lose different shared addresses; the third user's live address is
// retained throughout both commits.
func TestE4SharedRecoveryBatchPostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)
		moveE4BindingBToSeparateNode(t, f, fixture)
		userC := uuid.New()
		assignmentIDs := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
		f.cleanup(func() {
			ctx := context.Background()
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE id=ANY($1::uuid[])", assignmentIDs)
			_, _ = f.pool.Exec(ctx, "DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", fixture.group, userC)
			_, _ = f.pool.Exec(ctx, "DELETE FROM users WHERE id=$1", userC)
		})
		f.exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,
			amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,enabled_protocols,updated_at)
			VALUES($1,$2,$3,'active',$4,'fixture-hy','fixture-wg-private','fixture-wg-public','fixture-naive',$1,'["xray"]',now())`,
			userC, "paccess-c", "product-access-c", "product-access-token-c")
		f.exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", fixture.group, userC)
		f.exec(`UPDATE users SET enabled_protocols='["xray"]' WHERE id=ANY($1::uuid[])`, []uuid.UUID{fixture.userA, fixture.userB, userC})
		f.exec("UPDATE nodes SET address='127.0.0.1', cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true,"sharedSourceV1":true}`, fixture.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE p.id=b.profile_id AND b.id = ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
			[]uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.login(t)

		productID := uuid.New()
		f.cleanup(func() {
			ctx := context.Background()
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
		})
		status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0, "bindingIds": []string{fixture.bindingA.String()},
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("create batch recovery product: HTTP %d (%s)", status, responseError(body))
		}
		users := []uuid.UUID{fixture.userA, fixture.userB, userC}
		for i, user := range users {
			status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentIDs[i].String(), map[string]any{
				"expectedVersion": 0, "productId": productID.String(), "userId": user.String(), "denied": false, "revoked": false,
			}, f.origin)
			if status != http.StatusOK || mapString(body, "status") != "queued" {
				t.Fatalf("grant batch recovery user %s: HTTP %d (%s)", user, status, responseError(body))
			}
		}

		addresses := seedBatchRecoveryInventory(t, f, fixture.node)
		sort.Slice(addresses, func(i, j int) bool { return addresses[i].ID.String() < addresses[j].ID.String() })
		poolPath := "/api/product-access/products/" + productID.String() + "/shared-pool"
		recoveryPath := poolPath + "/recovery"
		status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
			"action": "configure", "expectedRevision": 0, "softLimit": 1, "hardLimit": 100,
			"candidates": []map[string]any{
				{"addressId": addresses[0].ID.String(), "weight": 1},
				{"addressId": addresses[1].ID.String(), "weight": 1},
				{"addressId": addresses[2].ID.String(), "weight": 2},
			},
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("configure batch recovery pool: HTTP %d (%s)", status, responseError(body))
		}
		revision, _, assignments := assertSharedPoolView(t, body, productID, fixture.node, 0)
		for i, user := range users {
			status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
				"action": "assign", "expectedRevision": revision, "userId": user.String(), "squadId": fixture.group.String(),
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("assign batch recovery user %s: HTTP %d (%s)", user, status, responseError(body))
			}
			revision, _, assignments = assertSharedPoolView(t, body, productID, fixture.node, revision)
			if len(assignments) != i+1 {
				t.Fatalf("batch recovery assignment count=%d want=%d", len(assignments), i+1)
			}
		}
		assignedByUser := make(map[string]string, len(assignments))
		for _, row := range assignments {
			assignedByUser[mapString(row, "userId")] = mapString(row, "addressId")
		}
		firstFailed, secondFailed, thirdLive := addresses[0], addresses[1], addresses[2]
		if assignedByUser[fixture.userA.String()] != firstFailed.ID.String() || assignedByUser[fixture.userB.String()] != secondFailed.ID.String() || assignedByUser[userC.String()] != thirdLive.ID.String() {
			t.Fatalf("allocator did not produce deterministic three-address fixture: %#v", assignedByUser)
		}

		// Recovery authorization requires acknowledged shared tickets for the
		// reserved users, while the third user's ticket must remain untouched.
		for i, user := range users {
			status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentIDs[i].String()+"/personal-source", map[string]any{
				"action": "attachShared", "expectedVersion": 1, "expectedRevision": revision, "addressId": assignedByUser[user.String()],
			}, f.origin)
			if status != http.StatusOK || mapString(body, "status") != "queued" {
				t.Fatalf("attach shared batch user %s: HTTP %d (%s)", user, status, responseError(body))
			}
		}
		initialAgent := &e4PersonalDeliveryAgent{}
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, initialAgent); err != nil {
			t.Fatalf("initial batch shared ACKs: %v", err)
		}
		if len(initialAgent.grants) != 3 {
			t.Fatalf("initial batch shared ACK grants=%d want=3", len(initialAgent.grants))
		}

		poolID := uuid.NewSHA1(productID, []byte("iceslab/shared/xray/v1")).String()
		saveBatchRecoveryInventory(t, f, fixture.node, []batchRecoveryAddress{secondFailed, thirdLive})
		status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
			"action": "preview", "expectedRevision": revision, "failedAddressId": firstFailed.ID.String(),
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("first batch preview: HTTP %d (%s)", status, responseError(body))
		}
		firstDigest := mapString(body, "digest")
		assertBatchRecoveryPlan(t, body, revision, fixture.userA, firstFailed.ID.String(), thirdLive.ID.String())
		status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
			"action": "commit", "expectedRevision": revision, "failedAddressId": firstFailed.ID.String(), "digest": firstDigest, "batchSize": 1,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("first batch commit: HTTP %d (%s)", status, responseError(body))
		}
		firstRevision := mapInt64(body, "revision")
		if firstRevision <= revision || mapString(body, "digest") != firstDigest {
			t.Fatalf("first batch revision/digest mismatch: %#v", body)
		}
		revision = firstRevision
		_, _, assignments = readBatchRecoveryPool(t, f, poolPath, productID, fixture.node)
		assertBatchAssignment(t, assignments, fixture.userA, thirdLive.ID.String())
		assertBatchAssignment(t, assignments, fixture.userB, secondFailed.ID.String())
		assertBatchAssignment(t, assignments, userC, thirdLive.ID.String())

		// The second preview is a new plan for the second lost address. The
		// third user's live address is deliberately retained in the inventory.
		saveBatchRecoveryInventory(t, f, fixture.node, []batchRecoveryAddress{thirdLive})
		status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
			"action": "preview", "expectedRevision": revision, "failedAddressId": secondFailed.ID.String(),
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("second batch preview: HTTP %d (%s)", status, responseError(body))
		}
		secondDigest := mapString(body, "digest")
		assertBatchRecoveryPlan(t, body, revision, fixture.userB, secondFailed.ID.String(), thirdLive.ID.String())
		status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
			"action": "commit", "expectedRevision": revision, "failedAddressId": secondFailed.ID.String(), "digest": secondDigest, "batchSize": 1,
		}, f.origin)
		if status != http.StatusConflict {
			t.Fatalf("second batch commit during cooldown: HTTP %d (%s)", status, responseError(body))
		}
		assertBatchAssignmentState(t, f, poolPath, productID, fixture.node, revision, fixture.userB, secondFailed.ID.String(), userC, thirdLive.ID.String())
		f.exec("UPDATE panel.shared_exit_pools SET next_batch_at='epoch'::timestamptz WHERE pool_id=$1", poolID)
		status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
			"action": "commit", "expectedRevision": revision, "failedAddressId": secondFailed.ID.String(), "digest": secondDigest, "batchSize": 1,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("second batch commit: HTTP %d (%s)", status, responseError(body))
		}
		if mapInt64(body, "revision") <= revision || mapString(body, "digest") != secondDigest {
			t.Fatalf("second batch revision/digest mismatch: %#v", body)
		}
		_, _, assignments = readBatchRecoveryPool(t, f, poolPath, productID, fixture.node)
		assertBatchAssignment(t, assignments, fixture.userA, thirdLive.ID.String())
		assertBatchAssignment(t, assignments, fixture.userB, thirdLive.ID.String())
		assertBatchAssignment(t, assignments, userC, thirdLive.ID.String())
	})
}

type batchRecoveryAddress struct {
	ID        uuid.UUID
	LocalIP   string
	Interface string
	PublicIP  string
}

func seedBatchRecoveryInventory(t *testing.T, f productAccessOperator, node uuid.UUID) []batchRecoveryAddress {
	t.Helper()
	addresses := []batchRecoveryAddress{
		{ID: exitrights.StableAddressID(node, "eth0", "10.77.0.11"), LocalIP: "10.77.0.11", Interface: "eth0", PublicIP: "1.1.1.1"},
		{ID: exitrights.StableAddressID(node, "eth1", "10.77.0.12"), LocalIP: "10.77.0.12", Interface: "eth1", PublicIP: "8.8.8.8"},
		{ID: exitrights.StableAddressID(node, "eth2", "10.77.0.13"), LocalIP: "10.77.0.13", Interface: "eth2", PublicIP: "9.9.9.9"},
	}
	saveBatchRecoveryInventory(t, f, node, addresses)
	f.cleanup(func() { f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", node) })
	return addresses
}

func saveBatchRecoveryInventory(t *testing.T, f productAccessOperator, node uuid.UUID, addresses []batchRecoveryAddress) {
	t.Helper()
	store := addressinventory.New(f.pool)
	ticket, err := store.Begin(f.ctx, node)
	if err != nil || ticket <= 0 {
		t.Fatalf("begin batch recovery inventory: ticket=%d err=%v", ticket, err)
	}
	observations := make([]wire.AddressObservation, 0, len(addresses))
	for _, address := range addresses {
		observations = append(observations, wire.AddressObservation{
			ID: address.ID.String(), Interface: address.Interface, LocalIP: address.LocalIP, PrefixLength: 24, Up: true, Kind: "host",
			Observations: []wire.AddressProbe{{Observer: "observer-a", PublicIP: address.PublicIP, Status: "ok"}, {Observer: "observer-b", PublicIP: address.PublicIP, Status: "ok"}},
		})
	}
	now := time.Now().UTC()
	snapshot := wire.AddressSnapshot{Schema: 1, NodeID: node.String(), Generation: uuid.NewString(), Revision: "1", ObservedAt: nextSharedObservation(t, f, node, now), Addresses: observations, Routes: []wire.AddressRoute{}}
	if saved, err := store.Save(f.ctx, node, ticket, snapshot, now); err != nil || !saved {
		t.Fatalf("save batch recovery inventory: saved=%v err=%v", saved, err)
	}
}

func assertBatchRecoveryPlan(t *testing.T, body map[string]any, revision int64, user uuid.UUID, from, to string) {
	t.Helper()
	assertExactKeys(t, body, "revision", "digest", "moves")
	if mapInt64(body, "revision") != revision || mapString(body, "digest") == "" {
		t.Fatalf("invalid batch recovery plan: %#v", body)
	}
	moves := mapObjects(body, "moves")
	if len(moves) != 1 {
		t.Fatalf("batch recovery planned unexpected moves: %#v", moves)
	}
	assertExactKeys(t, moves[0], "userId", "fromAddressId", "toAddressId")
	if mapString(moves[0], "userId") != user.String() || mapString(moves[0], "fromAddressId") != from || mapString(moves[0], "toAddressId") != to {
		t.Fatalf("batch recovery move mismatch: %#v", moves[0])
	}
}

func readBatchRecoveryPool(t *testing.T, f productAccessOperator, path string, product, node uuid.UUID) (int64, []map[string]any, []map[string]any) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, path, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read batch recovery pool: HTTP %d (%s)", status, responseError(body))
	}
	return assertSharedPoolView(t, body, product, node, 0)
}

func assertBatchAssignment(t *testing.T, assignments []map[string]any, user uuid.UUID, address string) {
	t.Helper()
	for _, row := range assignments {
		if mapString(row, "userId") == user.String() {
			if mapString(row, "addressId") != address {
				t.Fatalf("user %s assigned to %s, want %s", user, mapString(row, "addressId"), address)
			}
			return
		}
	}
	t.Fatalf("user %s missing from shared assignments", user)
}

func assertBatchAssignmentState(t *testing.T, f productAccessOperator, path string, product, node uuid.UUID, revision int64, userB uuid.UUID, addressB string, userC uuid.UUID, addressC string) {
	t.Helper()
	gotRevision, _, assignments := readBatchRecoveryPool(t, f, path, product, node)
	if gotRevision != revision || len(assignments) != 3 {
		t.Fatalf("pool changed during cooldown: revision=%d assignments=%d", gotRevision, len(assignments))
	}
	assertBatchAssignment(t, assignments, userB, addressB)
	assertBatchAssignment(t, assignments, userC, addressC)
}
