package parity_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestE4SharedRecoveryPostgres verifies operator-reviewed recovery of a shared
// reservation. The first recovery is deliberately performed before any
// personal-source attach; the second repeats it after an attach and worker ACK.
func TestE4SharedRecoveryPostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)
		moveE4BindingBToSeparateNode(t, f, fixture)
		f.exec(`UPDATE users SET enabled_protocols='["xray"]' WHERE id=$1`, fixture.userA)
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", fixture.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE p.id=b.profile_id AND b.id = ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
			[]uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true,"sharedSourceV1":true}`, fixture.node)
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
			t.Fatalf("create recovery product: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": 0, "productId": productID.String(), "userId": fixture.userA.String(), "denied": false, "revoked": false,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("grant recovery product: HTTP %d (%s)", status, responseError(body))
		}

		addressIDs := seedSharedPoolInventory(t, f, fixture.node)
		poolPath := "/api/product-access/products/" + productID.String() + "/shared-pool"
		recoveryPath := poolPath + "/recovery"
		status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
			"action": "configure", "expectedRevision": 0, "softLimit": 50, "hardLimit": 100,
			"candidates": []map[string]any{{"addressId": addressIDs[0].String(), "weight": 1}, {"addressId": addressIDs[1].String(), "weight": 1}},
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("configure recovery pool: HTTP %d (%s)", status, responseError(body))
		}
		revision, _, assignments := assertSharedPoolView(t, body, productID, fixture.node, 0)
		if len(assignments) != 0 {
			t.Fatal("recovery pool unexpectedly had assignments before reserve")
		}
		status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
			"action": "assign", "expectedRevision": revision, "userId": fixture.userA.String(), "squadId": fixture.group.String(),
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("assign recovery pool: HTTP %d (%s)", status, responseError(body))
		}
		revision, _, assignments = assertSharedPoolView(t, body, productID, fixture.node, revision)
		if len(assignments) != 1 {
			t.Fatal("recovery pool assignment was not durable")
		}
		failedAddress := mapString(assignments[0], "addressId")
		targetAddress := addressIDs[0].String()
		targetLocalIP := "10.77.0.11"
		if failedAddress == targetAddress {
			targetAddress, targetLocalIP = addressIDs[1].String(), "10.77.0.12"
		}
		poolID := uuid.NewSHA1(productID, []byte("iceslab/shared/xray/v1")).String()
		markRecoveryLoss(t, f, fixture.node, targetAddress, targetLocalIP)

		var preview map[string]any
		t.Run("foreign_origin_403_no_mutation", func(t *testing.T) {
			status, body := f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
				"action": "preview", "expectedRevision": revision, "failedAddressId": failedAddress,
			}, "https://foreign.invalid")
			if status != http.StatusForbidden {
				t.Fatalf("foreign-origin recovery preview: HTTP %d (%s), want 403", status, responseError(body))
			}
			assertRecoveryPoolUnchanged(t, f, poolPath, productID, fixture.node, revision, failedAddress)
		})
		t.Run("preview_failed_address_is_read_only", func(t *testing.T) {
			beforeRevision, _, beforeAssignments := readRecoveryPool(t, f, poolPath, productID, fixture.node)
			if beforeRevision != revision || len(beforeAssignments) != 1 || mapString(beforeAssignments[0], "addressId") != failedAddress {
				t.Fatal("failed-address fixture was not preserved before preview")
			}
			status, preview = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
				"action": "preview", "expectedRevision": revision, "failedAddressId": failedAddress,
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("recovery preview: HTTP %d (%s)", status, responseError(preview))
			}
			assertRecoveryPlan(t, preview, revision, fixture.userA, failedAddress, targetAddress)
			afterRevision, _, afterAssignments := readRecoveryPool(t, f, poolPath, productID, fixture.node)
			if afterRevision != beforeRevision || len(afterAssignments) != 1 || mapString(afterAssignments[0], "addressId") != failedAddress {
				t.Fatal("recovery preview mutated the reservation")
			}
		})

		t.Run("healthy_address_and_stale_revision_are_409", func(t *testing.T) {
			for name, failed := range map[string]string{"healthy": targetAddress, "stale": failedAddress} {
				t.Run(name, func(t *testing.T) {
					wantRevision := revision
					if name == "stale" {
						wantRevision--
					}
					status, body := f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
						"action": "preview", "expectedRevision": wantRevision, "failedAddressId": failed,
					}, f.origin)
					if status != http.StatusConflict {
						t.Fatalf("invalid recovery preview: HTTP %d (%s)", status, responseError(body))
					}
					assertRecoveryPoolUnchanged(t, f, poolPath, productID, fixture.node, revision, failedAddress)
				})
			}
		})

		var digest string
		t.Run("tampered_digest_is_409_without_mutation", func(t *testing.T) {
			digest = mapString(preview, "digest")
			if len(digest) != 64 {
				t.Fatal("invalid approval digest")
			}
			tampered := "0" + digest[1:]
			if digest == tampered {
				tampered = "1" + digest[1:]
			}
			status, body := f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
				"action": "commit", "expectedRevision": revision, "failedAddressId": failedAddress, "digest": tampered, "batchSize": 1,
			}, f.origin)
			if status != http.StatusConflict {
				t.Fatalf("tampered recovery commit: HTTP %d (%s)", status, responseError(body))
			}
			assertRecoveryPoolUnchanged(t, f, poolPath, productID, fixture.node, revision, failedAddress)
		})

		t.Run("commit_moves_only_actual_assignment", func(t *testing.T) {
			status, body := f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
				"action": "commit", "expectedRevision": revision, "failedAddressId": failedAddress, "digest": digest, "batchSize": 1,
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("recovery commit: HTTP %d (%s)", status, responseError(body))
			}
			newRevision := assertRecoveryPlan(t, body, revision, fixture.userA, failedAddress, targetAddress)
			if newRevision <= revision || mapString(body, "digest") != digest {
				t.Fatalf("recovery commit revision/digest mismatch: %#v", body)
			}
			revision = newRevision
			_, _, assignments = readRecoveryPool(t, f, poolPath, productID, fixture.node)
			if len(assignments) != 1 || mapString(assignments[0], "addressId") != targetAddress {
				t.Fatalf("recovery commit did not move the durable assignment: %#v", assignments)
			}
		})

		t.Run("attach_shared_then_recover_and_ack_again", func(t *testing.T) {
			// Restore both addresses through the real inventory writer and the
			// operator configure path; never repair candidate health with SQL.
			allAddressIDs := seedSharedPoolInventory(t, f, fixture.node)
			status, body := f.request(t, true, http.MethodPut, poolPath, map[string]any{
				"action": "configure", "expectedRevision": revision, "softLimit": 50, "hardLimit": 100,
				"candidates": []map[string]any{{"addressId": allAddressIDs[0].String(), "weight": 1}, {"addressId": allAddressIDs[1].String(), "weight": 1}},
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("restore both recovery addresses: HTTP %d (%s)", status, responseError(body))
			}
			revision, _, assignments = assertSharedPoolView(t, body, productID, fixture.node, revision)
			if len(assignments) != 1 || mapString(assignments[0], "addressId") != targetAddress {
				t.Fatalf("restored recovery pool moved the assignment unexpectedly: %#v", assignments)
			}
			status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String()+"/personal-source", map[string]any{
				"action": "attachShared", "expectedVersion": 1, "expectedRevision": revision, "addressId": targetAddress,
			}, f.origin)
			if status != http.StatusOK || mapString(body, "status") != "queued" {
				t.Fatalf("attach shared source after recovery: HTTP %d (%s)", status, responseError(body))
			}
			first := &e4PersonalDeliveryAgent{}
			if err := app.ReconcilePersonalSources(f.ctx, f.pool, first); err != nil {
				t.Fatalf("first shared recovery ACK: %v", err)
			}
			if len(first.grants) != 1 {
				t.Fatalf("first shared recovery ACK grants=%d", len(first.grants))
			}
			assertPersonalDeliveryCommand(t, first.grants[0], fixture, targetLocalIP)

			markRecoveryLoss(t, f, fixture.node, failedAddress, map[string]string{addressIDs[0].String(): "10.77.0.11", addressIDs[1].String(): "10.77.0.12"}[failedAddress])
			status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
				"action": "preview", "expectedRevision": revision, "failedAddressId": targetAddress,
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("second recovery preview: HTTP %d (%s)", status, responseError(body))
			}
			secondDigest := mapString(body, "digest")
			assertRecoveryPlan(t, body, revision, fixture.userA, targetAddress, failedAddress)
			status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
				"action": "commit", "expectedRevision": revision, "failedAddressId": targetAddress, "digest": secondDigest, "batchSize": 1,
			}, f.origin)
			if status != http.StatusConflict {
				t.Fatalf("second recovery commit during cooldown: HTTP %d (%s)", status, responseError(body))
			}
			assertRecoveryPoolUnchanged(t, f, poolPath, productID, fixture.node, revision, targetAddress)
			f.exec("UPDATE panel.shared_exit_pools SET next_batch_at='epoch'::timestamptz WHERE pool_id=$1", poolID)
			status, body = f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
				"action": "commit", "expectedRevision": revision, "failedAddressId": targetAddress, "digest": secondDigest, "batchSize": 1,
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("second recovery commit: HTTP %d (%s)", status, responseError(body))
			}
			revision = assertRecoveryPlan(t, body, revision, fixture.userA, targetAddress, failedAddress)
			status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("read product access before second ACK: HTTP %d (%s)", status, responseError(body))
			}
			var retired map[string]any
			for _, row := range mapObjects(productAccessRoot(body), "assignments") {
				if mapString(row, "id") == assignmentID.String() {
					retired = row
					break
				}
			}
			verified, verifiedType := retired["leaseVerified"]
			if retired == nil || !verifiedType || verified != false || retired["sharedSource"] != true {
				t.Fatalf("retired shared receipt was visible before second ACK: %#v", retired)
			}
			second := &e4PersonalDeliveryAgent{}
			if err := app.ReconcilePersonalSources(f.ctx, f.pool, second); err != nil {
				t.Fatalf("second shared recovery ACK: %v", err)
			}
			if len(second.grants) != 1 {
				t.Fatalf("second shared recovery ACK grants=%d", len(second.grants))
			}
			assertPersonalDeliveryCommand(t, second.grants[0], fixture, map[string]string{addressIDs[0].String(): "10.77.0.11", addressIDs[1].String(): "10.77.0.12"}[failedAddress])
		})
	})
}

func markRecoveryLoss(t *testing.T, f productAccessOperator, node uuid.UUID, healthy, healthyLocalIP string) {
	t.Helper()
	saveRecoveryInventory(t, f, node, healthy, healthyLocalIP)
}

func saveRecoveryInventory(t *testing.T, f productAccessOperator, node uuid.UUID, keepID, keepLocalIP string) {
	t.Helper()
	store := addressinventory.New(f.pool)
	ticket, err := store.Begin(f.ctx, node)
	if err != nil || ticket <= 0 {
		t.Fatalf("begin recovery inventory: ticket=%d err=%v", ticket, err)
	}
	publicIP := "1.1.1.1"
	iface := "eth0"
	if keepLocalIP == "10.77.0.12" {
		publicIP = "8.8.8.8"
		iface = "eth1"
	}
	snapshot := wire.AddressSnapshot{
		Schema: 1, NodeID: node.String(), Generation: uuid.NewString(), Revision: "2", ObservedAt: nextSharedObservation(t, f, node, time.Now().UTC()),
		Addresses: []wire.AddressObservation{{ID: keepID, Interface: iface, LocalIP: keepLocalIP, PrefixLength: 24, Up: true, Kind: "host", Observations: []wire.AddressProbe{{Observer: "observer-a", PublicIP: publicIP, Status: "ok"}, {Observer: "observer-b", PublicIP: publicIP, Status: "ok"}}}},
		Routes:    []wire.AddressRoute{},
	}
	if saved, err := store.Save(f.ctx, node, ticket, snapshot, time.Now().UTC()); err != nil || !saved {
		t.Fatalf("save recovery inventory: saved=%v err=%v", saved, err)
	}
}

func readRecoveryPool(t *testing.T, f productAccessOperator, path string, product, node uuid.UUID) (int64, []map[string]any, []map[string]any) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, path, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read recovery pool: HTTP %d (%s)", status, responseError(body))
	}
	return assertSharedPoolView(t, body, product, node, 0)
}

func assertRecoveryPoolUnchanged(t *testing.T, f productAccessOperator, path string, product, node uuid.UUID, revision int64, address string) {
	t.Helper()
	gotRevision, _, assignments := readRecoveryPool(t, f, path, product, node)
	if gotRevision != revision || len(assignments) != 1 || mapString(assignments[0], "addressId") != address {
		t.Fatalf("recovery failure mutated pool: revision=%d assignments=%#v", gotRevision, assignments)
	}
}

func assertRecoveryPlan(t *testing.T, body map[string]any, minimumRevision int64, user uuid.UUID, from, to string) int64 {
	t.Helper()
	assertExactKeys(t, body, "revision", "digest", "moves")
	revision := mapInt64(body, "revision")
	if revision < minimumRevision || mapString(body, "digest") == "" {
		t.Fatalf("invalid recovery revision/digest: %#v", body)
	}
	moves := mapObjects(body, "moves")
	if len(moves) != 1 {
		t.Fatalf("recovery returned non-factual moves: %#v", moves)
	}
	assertExactKeys(t, moves[0], "userId", "fromAddressId", "toAddressId")
	if mapString(moves[0], "userId") != user.String() || mapString(moves[0], "fromAddressId") != from || mapString(moves[0], "toAddressId") != to {
		t.Fatalf("recovery move mismatch: %#v", moves[0])
	}
	return revision
}
