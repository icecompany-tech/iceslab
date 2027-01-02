package parity_test

import (
	"net/http"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// TestE4MigrationRegistryPostgres keeps the same two accounts through import,
// review and live delivery. B's dedicated node is reserved throughout the run.
func TestE4MigrationRegistryPostgres(t *testing.T) {
	if os.Getenv("ICESLAB_E4_MIGRATION_REGISTRY") != "1" {
		t.Skip("requires the isolated migration registry bridge")
	}
	root := validateE4BridgeDir(t, os.Getenv("ICESLAB_E4_BRIDGE_DIR"))
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		x := t2714EmptyTopology(t, f)
		registerE4PersonalRelay(t, f, x, root)
		f.login(t)
		rows := t2714LoadAccounts(t, f, x.group)
		x.userA, x.userB = rows[0].User, rows[1].User
		productA, productB := uuid.New(), uuid.New()
		assignmentA, assignmentB := uuid.New(), uuid.New()
		dedicatedNode := uuid.New()
		f.cleanup(func() {
			f.exec("DELETE FROM panel.product_access_assignments WHERE id=ANY($1::uuid[])", []uuid.UUID{assignmentA, assignmentB})
			f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", "dedicated-node:"+assignmentB.String())
			f.exec("DELETE FROM panel.inbound_retirements WHERE node_id=$1", dedicatedNode)
			f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=ANY($1::uuid[])", []uuid.UUID{dedicatedNode, x.node})
			f.exec("DELETE FROM nodes WHERE id=$1", dedicatedNode)
			products := []uuid.UUID{productA, productB}
			f.exec("DELETE FROM panel.product_access_bindings WHERE product_id=ANY($1::uuid[])", products)
			f.exec("DELETE FROM panel.product_access_products WHERE product_id=ANY($1::uuid[])", products)
		})
		t276CreateLeaseProduct(t, f, productA, assignmentA, x.userA, x.bindingA)
		t276CreateLeaseProduct(t, f, productB, assignmentB, x.userB, x.bindingB)
		checkDenial := t2714DenyOtherProduct(t, f, x.userA, productB)
		checkDenial()
		t2714AssertAccounts(t, f, rows, "disabled")
		for _, row := range rows {
			status, _ := f.request(t, true, http.MethodPut, "/api/users/"+row.User.String(), map[string]any{"status": "active"}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("activate imported account: HTTP %d", status)
			}
		}
		assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{x.userA: {x.bindingA}, x.userB: {x.bindingB}})
		devices := t2714EnrollDevices(t, f, rows)
		check := func() {
			checkDenial()
			t2714AssertAccounts(t, f, rows, "active")
			t2714AssertDevices(t, f, rows, devices)
		}
		check()

		primary := batchRecoveryAddress{LocalIP: "10.91.0.27", Interface: "eth0", PublicIP: "208.67.221.241"}
		primary.ID = exitrights.StableAddressID(dedicatedNode, primary.Interface, primary.LocalIP)
		secondary := batchRecoveryAddress{LocalIP: "10.91.0.28", Interface: "eth1", PublicIP: "208.67.221.242"}
		secondary.ID = exitrights.StableAddressID(dedicatedNode, secondary.Interface, secondary.LocalIP)
		f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'t27-registry-dedicated','127.0.0.1:41127','online',decode('00','hex'),now())", dedicatedNode)
		saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{primary})
		seedDedicatedRetirement(t, f, dedicatedNode)
		path := "/api/product-access/assignments/" + assignmentB.String() + "/dedicated-node"
		status, body := f.request(t, true, http.MethodPut, path, map[string]any{
			"action": "reserve", "expectedVersion": 1, "expectedProductVersion": 1,
			"nodeId": dedicatedNode.String(), "ttlSeconds": 3600, "quarantineSeconds": 1,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("reserve dedicated node for imported account: HTTP %d", status)
		}
		assertDedicatedOperatorReply(t, body, 2, "reserved")
		readDedicated := func() t276DedicatedReservation {
			assertDedicatedOperatorEvents(t, f, assignmentB, 1)
			return t276ReadDedicatedReservation(t, f, assignmentB, productB, x.userB, dedicatedNode, primary.ID, primary.PublicIP)
		}
		dedicated := readDedicated()
		saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{primary, secondary})
		personal := t276ReservePersonal(t, f, x, productA, assignmentA)
		t276AssertLeaseOwners(t, f, x, productA, productB, dedicatedNode, dedicated.id, personal)
		full := t2714ReadRegistry(t, f, rows)
		t2714CheckDenial(t, f, rows, full, productB)
		rows = t2714ApplyDelta(t, f, rows, full)
		check()
		t2714LiveRegistry(t, f, x, assignmentA, personal, root, rows)
		after := readDedicated()
		if after.id != dedicated.id || !after.expires.Equal(dedicated.expires) || !after.updated.Equal(dedicated.updated) {
			t.Fatal("personal withdrawal changed the dedicated reservation")
		}
		var preserved bool
		err := f.pool.QueryRow(f.ctx, `SELECT count(*) = 2 AND
			count(*) FILTER (WHERE host(public_ip) = $2) = 1 AND
			count(*) FILTER (WHERE host(public_ip) = $3) = 1
			FROM panel.exit_lease_address_claims WHERE lease_id = $1`,
			dedicated.id, primary.PublicIP, secondary.PublicIP).Scan(&preserved)
		if err != nil || !preserved {
			t.Fatal("personal withdrawal changed the dedicated address set")
		}
		check()
	})
}
