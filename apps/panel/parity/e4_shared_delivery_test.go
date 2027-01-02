package parity_test

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestE4SharedDeliveryPostgres follows a reserved address through the same
// worker boundary as personal delivery. The pool is configured and assigned
// through the operator API; the fake only records typed agent commands.
func TestE4SharedDeliveryPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)
		moveE4BindingBToSeparateNode(t, f, fixture)
		f.exec(`UPDATE users SET enabled_protocols='["xray"]' WHERE id=$1`, fixture.userA)
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", fixture.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE p.id=b.profile_id AND b.id = ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
			[]uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.login(t)

		productID, assignmentID := uuid.New(), uuid.New()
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
			t.Fatalf("seed shared-delivery product: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": 0, "productId": productID.String(), "userId": fixture.userA.String(), "denied": false, "revoked": false,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("seed shared-delivery assignment: HTTP %d (%s)", status, responseError(body))
		}

		var tokenA string
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", fixture.userA).Scan(&tokenA); err != nil {
			t.Fatal("read user A subscription token")
		}
		bridgeDir := os.Getenv("ICESLAB_E4_SHARED_BRIDGE_DIR")
		if bridgeDir != "" {
			registerE4PersonalRelay(t, f, fixture, bridgeDir)
		}
		addressIDs := seedSharedPoolInventory(t, f, fixture.node)
		poolPath := "/api/product-access/products/" + productID.String() + "/shared-pool"
		catalog := []map[string]any{{"addressId": addressIDs[0].String(), "weight": 1}, {"addressId": addressIDs[1].String(), "weight": 1}}
		if bridgeDir != "" {
			// Only the first address is installed in the isolated live namespace.
			catalog = catalog[:1]
		}
		status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
			"action": "configure", "expectedRevision": 0, "softLimit": 50, "hardLimit": 100,
			"candidates": catalog,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("configure shared-delivery pool: HTTP %d (%s)", status, responseError(body))
		}
		poolRevision, candidates, assignments := assertSharedPoolView(t, body, productID, fixture.node, 0)
		if len(candidates) != len(catalog) || len(assignments) != 0 {
			t.Fatal("shared-delivery pool returned the wrong confirmed catalog")
		}
		status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
			"action": "assign", "expectedRevision": poolRevision, "userId": fixture.userA.String(), "squadId": fixture.group.String(),
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("assign shared-delivery pool: HTTP %d (%s)", status, responseError(body))
		}
		poolRevision, _, assignments = assertSharedPoolView(t, body, productID, fixture.node, poolRevision)
		if len(assignments) != 1 || mapString(assignments[0], "addressId") != addressIDs[0].String() && mapString(assignments[0], "addressId") != addressIDs[1].String() {
			t.Fatal("shared-delivery assignment did not target its own pool")
		}
		reservedAddress := mapString(assignments[0], "addressId")
		reservedLocalIP := "10.77.0.11"
		if reservedAddress == addressIDs[1].String() {
			reservedLocalIP = "10.77.0.12"
		}

		f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true,"sharedSourceV1":true}`, fixture.node)
		sharedPath := "/api/product-access/assignments/" + assignmentID.String() + "/personal-source"

		t.Run("stale_pool_revision_409_preserves_assignment", func(t *testing.T) {
			status, _ := f.request(t, true, http.MethodPut, sharedPath, map[string]any{
				"action": "attachShared", "expectedVersion": 1, "expectedRevision": poolRevision - 1, "addressId": reservedAddress,
			}, f.origin)
			if status != http.StatusConflict {
				t.Fatalf("stale shared attach: HTTP %d, want 409", status)
			}
			assertAssignmentVersion(t, f, assignmentID, 1)
		})

		t.Run("foreign_address_409_preserves_assignment", func(t *testing.T) {
			status, _ := f.request(t, true, http.MethodPut, sharedPath, map[string]any{
				"action": "attachShared", "expectedVersion": 1, "expectedRevision": poolRevision, "addressId": uuid.NewString(),
			}, f.origin)
			if status != http.StatusConflict {
				t.Fatalf("foreign shared address: HTTP %d, want 409", status)
			}
			assertAssignmentVersion(t, f, assignmentID, 1)
		})

		t.Run("old_node_without_shared_capability_409", func(t *testing.T) {
			f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true,"sharedSourceV1":false}`, fixture.node)
			status, _ := f.request(t, true, http.MethodPut, sharedPath, map[string]any{
				"action": "attachShared", "expectedVersion": 1, "expectedRevision": poolRevision, "addressId": reservedAddress,
			}, f.origin)
			if status != http.StatusConflict {
				t.Fatalf("old shared-source node: HTTP %d, want 409", status)
			}
			assertAssignmentVersion(t, f, assignmentID, 1)
			f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true,"sharedSourceV1":true}`, fixture.node)
		})

		t.Run("attach_shared_pending_hides_direct_until_ack", func(t *testing.T) {
			status, body := f.request(t, true, http.MethodPut, sharedPath, map[string]any{
				"action": "attachShared", "expectedVersion": 1, "expectedRevision": poolRevision, "addressId": reservedAddress,
			}, f.origin)
			if status != http.StatusOK || mapString(body, "status") != "queued" {
				t.Fatalf("attach shared source: HTTP %d (%s)", status, responseError(body))
			}
			assertAssignmentVersion(t, f, assignmentID, 2)
			assertSharedDeliveryStatus(t, f, assignmentID, false)
			raw := awaitRawSubscription(t, f, tokenA, func(raw string) bool {
				return strings.TrimSpace(raw) != "" && !rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444")
			})
			if strings.TrimSpace(raw) == "" {
				t.Fatal("pre-ACK subscription was empty")
			}
			if rawHasVLESSPort(raw, "443") {
				t.Fatal("shared source published Direct before agent ACK")
			}
			status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
				"action": "revoke", "expectedRevision": poolRevision, "userId": fixture.userA.String(),
			}, f.origin)
			if status != http.StatusForbidden {
				t.Fatalf("release active shared slot: HTTP %d (%s), want 403", status, responseError(body))
			}
		})

		if bridgeDir != "" {
			if t.Failed() {
				return
			}
			runE4PersonalMTLSBridge(t, f, fixture, assignmentID, tokenA, bridgeDir)
			return
		}
		t.Run("worker_ack_publishes_reserved_address", func(t *testing.T) {
			// A group deny must not commit while the worker holds the source
			// delivery locks. Exercise the same session lock as a real send.
			var denyStatus int
			err := membership.WithPersonalDelivery(f.ctx, f.pool, fixture.userA, fixture.node, func(_ *pgxpool.Conn) error {
				denyStatus, _ = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+uuid.NewString(), map[string]any{
					"expectedVersion": 0, "productId": productID.String(), "squadId": fixture.group.String(), "denied": true, "revoked": false,
				}, f.origin)
				return nil
			})
			if err != nil || denyStatus != http.StatusConflict {
				t.Fatalf("in-flight squad restriction: HTTP %d, err=%v", denyStatus, err)
			}
			agent := &e4PersonalDeliveryAgent{}
			if err := app.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
				t.Fatalf("reconcile shared source: %v", err)
			}
			if len(agent.grants) != 1 {
				t.Fatalf("expected one shared source grant, got %d", len(agent.grants))
			}
			assertPersonalDeliveryCommand(t, agent.grants[0], fixture, reservedLocalIP)
			assertSharedDeliveryStatus(t, f, assignmentID, true)
			queued := &e4PersonalDeliveryAgent{}
			owned, err := membership.ReconcilePersonalMembership(f.ctx, f.pool, fixture.userA, fixture.node, queued)
			if err != nil || !owned || len(queued.removals) != 0 || len(queued.grants) != 0 {
				t.Fatal("ordinary membership reconciliation displaced a confirmed shared source")
			}
			_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool { return rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444") })
			status, body := f.request(t, true, http.MethodGet, "/api/users/"+fixture.userB.String()+"/endpoints", nil, f.origin)
			if status != http.StatusOK || endpointContainsPort(body, fixture.portA) {
				t.Fatal("shared reserved source leaked to user B")
			}
		})

		t.Run("ordinary_personal_revoke_removes_shared_publication", func(t *testing.T) {
			status, body := f.request(t, true, http.MethodPut, sharedPath, map[string]any{"action": "revoke", "expectedVersion": 2}, f.origin)
			if status != http.StatusOK || mapString(body, "status") != "queued" {
				t.Fatalf("revoke shared source: HTTP %d (%s)", status, responseError(body))
			}
			status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
				"action": "revoke", "expectedRevision": poolRevision, "userId": fixture.userA.String(),
			}, f.origin)
			if status != http.StatusConflict {
				t.Fatalf("release shared slot with live receipt: HTTP %d (%s), want 409", status, responseError(body))
			}
			removed := &e4PersonalDeliveryAgent{}
			if err := app.ReconcilePersonalSources(f.ctx, f.pool, removed); err != nil {
				t.Fatalf("reconcile revoked shared source: %v", err)
			}
			if len(removed.removals) != 1 || removed.removals[0].userID != fixture.userA.String() || removed.removals[0].nodeID != fixture.node {
				t.Fatal("revoked shared source did not require one matching RemoveUser")
			}
			_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool { return !rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444") })
			status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
				"action": "revoke", "expectedRevision": poolRevision, "userId": fixture.userA.String(),
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("release shared slot after RemoveUser: HTTP %d (%s), want 200", status, responseError(body))
			}
			newRevision, _, _ := assertSharedPoolView(t, body, productID, fixture.node, poolRevision)
			// A new user grant can reserve the same product, but the old
			// ticket still blocks ordinary delivery until the new ACK.
			next := uuid.New()
			status, _ = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+next.String(), map[string]any{
				"expectedVersion": 0, "productId": productID.String(), "userId": fixture.userA.String(), "denied": false, "revoked": false,
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("new shared grant HTTP %d", status)
			}
			status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
				"action": "assign", "expectedRevision": newRevision, "userId": fixture.userA.String(), "squadId": fixture.group.String(),
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("replacement shared reservation HTTP %d", status)
			}
			newRevision, _, slots := assertSharedPoolView(t, body, productID, fixture.node, newRevision)
			if len(slots) != 1 || endpointContainsPort(mustEndpoints(t, f, fixture.userA), fixture.portA) {
				t.Fatal("replacement reservation reopened ordinary delivery")
			}
			status, _ = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+next.String()+"/personal-source", map[string]any{
				"action": "attachShared", "expectedVersion": 1, "expectedRevision": newRevision, "addressId": mapString(slots[0], "addressId"),
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("attach replacement shared source HTTP %d", status)
			}
			fresh := &e4PersonalDeliveryAgent{}
			if err := app.ReconcilePersonalSources(f.ctx, f.pool, fresh); err != nil || len(fresh.grants) != 1 || fresh.grants[0].Revision <= removed.removals[0].revision {
				t.Fatal("replacement shared source did not receive a new revision")
			}
			assertSharedDeliveryStatus(t, f, next, true)
			// A historical tombstone must not treat the new owner's ACK as
			// a pending withdrawal when editing the unchanged catalog.
			status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
				"action": "configure", "expectedRevision": newRevision, "softLimit": 48, "hardLimit": 100, "candidates": catalog,
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("occupied pool with replacement ACK: HTTP %d (%s)", status, responseError(body))
			}
			_, _, kept := assertSharedPoolView(t, body, productID, fixture.node, newRevision)
			if len(kept) != 1 || mapString(kept[0], "addressId") != mapString(slots[0], "addressId") {
				t.Fatal("editing limits moved active replacement")
			}
			assertSharedDeliveryStatus(t, f, next, true)
			_ = awaitRawSubscription(t, f, tokenA, func(raw string) bool { return rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444") })
		})
	})
}

func assertAssignmentVersion(t *testing.T, f productAccessOperator, id uuid.UUID, want int64) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
	if status != http.StatusOK || productAccessAssignmentVersion(t, body, id) != want {
		t.Fatalf("assignment version changed after rejected shared attach: HTTP %d", status)
	}
}

func assertSharedDeliveryStatus(t *testing.T, f productAccessOperator, id uuid.UUID, verified bool) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
	for _, a := range mapObjects(productAccessRoot(body), "assignments") {
		if mapString(a, "id") == id.String() && status == http.StatusOK && a["sharedSource"] == true && a["leaseVerified"] == verified {
			return
		}
	}
	t.Fatal("operator did not see expected shared source confirmation")
}
