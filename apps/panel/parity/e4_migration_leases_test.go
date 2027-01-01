package parity_test

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// TestE4MigrationLeasesPostgres rehearses the two panel-side reservations on
// synthetic accounts. Fixture inventory and lease receipts are not traffic proof.
func TestE4MigrationLeasesPostgres(t *testing.T) {
	bridgeDir := ""
	if os.Getenv("ICESLAB_E4_MIGRATION_LEASES") == "1" {
		bridgeDir = os.Getenv("ICESLAB_E4_BRIDGE_DIR")
		if bridgeDir == "" {
			t.Fatal("migration leases bridge requires ICESLAB_E4_BRIDGE_DIR")
		}
	}
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		bindings := []uuid.UUID{x.bindingA, x.bindingB}
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", x.node)
		f.exec("UPDATE hosts SET address_override='127.0.0.1', security_layer='none' WHERE binding_id=ANY($1::uuid[])", bindings)
		f.exec(`UPDATE profiles p SET config=$1::jsonb FROM profile_node_bindings b
			WHERE p.id=b.profile_id AND b.id=ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`, bindings)
		var relayAddress string
		if bridgeDir != "" {
			bridgeDir = validateE4BridgeDir(t, bridgeDir)
			registerE4PersonalRelay(t, f, x, bridgeDir)
			if err := f.pool.QueryRow(f.ctx, "SELECT address FROM nodes WHERE id=$1", x.node).Scan(&relayAddress); err != nil ||
				relayAddress == "" || relayAddress == "127.0.0.1" {
				t.Fatal("migration bridge did not register the entry relay")
			}
		}
		f.login(t)

		productA, productB := uuid.New(), uuid.New()
		assignmentA, assignmentB := uuid.New(), uuid.New()
		dedicatedNode := uuid.New()
		products := []uuid.UUID{productA, productB}
		f.cleanup(func() {
			f.exec("DELETE FROM panel.product_access_assignments WHERE id=ANY($1::uuid[])", []uuid.UUID{assignmentA, assignmentB})
			f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", "dedicated-node:"+assignmentB.String())
			f.exec("DELETE FROM panel.inbound_retirements WHERE node_id=$1", dedicatedNode)
			f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", dedicatedNode)
			f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", x.node)
			f.exec("DELETE FROM nodes WHERE id=$1", dedicatedNode)
			f.exec("DELETE FROM panel.product_access_bindings WHERE product_id=ANY($1::uuid[])", products)
			f.exec("DELETE FROM panel.product_access_products WHERE product_id=ANY($1::uuid[])", products)
		})

		now := time.Now().UTC().Truncate(time.Second)
		sourceA, sourceB := "t27-lease-a-"+uuid.NewString(), "t27-lease-b-"+uuid.NewString()
		expiryA, expiryB := now.Add(72*time.Hour), now.Add(96*time.Hour)
		f.exec(`UPDATE users SET source_id=$2,expire_at=$3,enabled_protocols='["xray"]' WHERE id=$1`, x.userA, sourceA, expiryA)
		f.exec(`UPDATE users SET source_id=$2,expire_at=$3,enabled_protocols='["xray"]' WHERE id=$1`, x.userB, sourceB, expiryB)
		assertAccounts := func() {
			t.Helper()
			var count int
			err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM users WHERE deleted_at IS NULL
				AND status='active' AND xray_uuid=id AND
				((id=$1 AND source_id=$2 AND expire_at=$3) OR (id=$4 AND source_id=$5 AND expire_at=$6))`,
				x.userA, sourceA, expiryA, x.userB, sourceB, expiryB).Scan(&count)
			if err != nil || count != 2 {
				t.Fatal("migration account identity or paid term changed")
			}
		}

		t276CreateLeaseProduct(t, f, productA, assignmentA, x.userA, x.bindingA)
		t276CreateLeaseProduct(t, f, productB, assignmentB, x.userB, x.bindingB)
		ordinary := map[uuid.UUID][]uuid.UUID{x.userA: {x.bindingA}, x.userB: {x.bindingB}}
		assertProductAccessScopes(t, f, x, ordinary)
		var tokenB string
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", x.userB).Scan(&tokenB); err != nil {
			t.Fatal("read synthetic migration subscription token")
		}
		hasOrdinaryB := func(raw string) bool {
			return rawHasVLESSPort(raw, "444") && !rawHasVLESSPort(raw, "443")
		}
		awaitRawSubscription(t, f, tokenB, hasOrdinaryB)

		const dedicatedLocal, dedicatedPublic = "10.91.0.27", "208.67.221.241"
		candidate := exitrights.StableAddressID(dedicatedNode, "eth0", dedicatedLocal)
		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
			VALUES($1,'t27-migration-dedicated','127.0.0.1:41127','online',decode('00','hex'),now())`, dedicatedNode)
		saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{{
			ID: candidate, LocalIP: dedicatedLocal, Interface: "eth0", PublicIP: dedicatedPublic,
		}})
		t276AssertLeaseInventory(t, f, dedicatedNode, candidate.String(), dedicatedPublic)

		path := "/api/product-access/assignments/" + assignmentB.String() + "/dedicated-node"
		reserve := map[string]any{
			"action": "reserve", "expectedVersion": 1, "expectedProductVersion": 1,
			"nodeId": dedicatedNode.String(), "ttlSeconds": 3600, "quarantineSeconds": 1,
		}
		readState := func(version, leaseVersion int64, state string) {
			t.Helper()
			status, body := f.request(t, true, http.MethodGet, path, nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("read migration dedicated reservation: HTTP %d", status)
			}
			assertDedicatedOperatorRead(t, body, version, leaseVersion, state)
		}
		readUnassigned := func() {
			t.Helper()
			readState(1, 0, "unassigned")
			var assignments, leases int
			err := f.pool.QueryRow(f.ctx, `SELECT
				(SELECT count(*) FROM panel.product_access_assignments
				  WHERE id=$1 AND product_id=$2 AND user_id=$3 AND squad_id IS NULL
				    AND version=1 AND NOT denied AND NOT revoked AND lease_id=$4 AND lease_version=0),
				(SELECT count(*) FROM panel.exit_leases
				  WHERE user_id=$3::uuid::text OR owner_id=$3::uuid::text OR product=$2::uuid::text OR node_id=$5)`,
				assignmentB, productB, x.userB, uuid.Nil, dedicatedNode.String()).Scan(&assignments, &leases)
			if err != nil || assignments != 1 || leases != 0 {
				t.Fatal("refused migration reserve changed an assignment or left a lease")
			}
			assertDedicatedOperatorEvents(t, f, assignmentB, 0)
			assertProductAccessScopes(t, f, x, ordinary)
			assertAccounts()
		}
		readUnassigned()
		jobs := riverJobMaxID(t, f.pool)
		status, _ := f.request(t, true, http.MethodPut, path, reserve, f.origin)
		if status != http.StatusConflict || riverJobMaxID(t, f.pool) != jobs {
			t.Fatalf("migration dedicated reserve without retirement: HTTP %d or queue changed", status)
		}
		readUnassigned()

		seedDedicatedRetirement(t, f, dedicatedNode)
		checkDedicatedAuditRollback(t, f, path, reserve)
		readUnassigned()

		status, body := f.request(t, true, http.MethodPut, path, reserve, f.origin)
		if status != http.StatusOK {
			t.Fatalf("reserve migration dedicated node: HTTP %d", status)
		}
		assertDedicatedOperatorReply(t, body, 2, "reserved")
		readState(2, 1, "reserved")
		assertDedicatedOperatorAssignment(t, f, assignmentB, 2, false)
		dedicated := t276ReadDedicatedReservation(t, f, assignmentB, productB, x.userB, dedicatedNode, candidate, dedicatedPublic)

		jobs = riverJobMaxID(t, f.pool)
		status, body = f.request(t, true, http.MethodPut, path, reserve, f.origin)
		if status != http.StatusConflict || mapString(body, "error") != "PRODUCT_ACCESS_CHANGED" || riverJobMaxID(t, f.pool) != jobs {
			t.Fatalf("stale migration dedicated reserve: HTTP %d, conflict code or queue changed", status)
		}
		readState(2, 1, "reserved")
		after := t276ReadDedicatedReservation(t, f, assignmentB, productB, x.userB, dedicatedNode, candidate, dedicatedPublic)
		if after.id != dedicated.id || !after.expires.Equal(dedicated.expires) || !after.updated.Equal(dedicated.updated) {
			t.Fatal("stale migration command changed lease identity, term, or revision timestamp")
		}
		assertDedicatedOperatorEvents(t, f, assignmentB, 1)
		assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{x.userA: {x.bindingA}, x.userB: {}})

		personal := t276ReservePersonal(t, f, x, productA, assignmentA)
		t276AssertLeaseInventory(t, f, x.node, personal.CandidateID, personal.PublicIP)
		t276AssertLeaseInventory(t, f, dedicatedNode, candidate.String(), dedicatedPublic)
		t276AssertLeaseOwners(t, f, x, productA, productB, dedicatedNode, dedicated.id, personal)
		assertAccounts()
		awaitRawSubscription(t, f, tokenB, func(raw string) bool { return strings.TrimSpace(raw) == "" })
		current := t276CheckReview(t, f, x, personal, dedicatedNode)
		t278CheckInventory(t, f, x, dedicatedNode, assignmentB, current)
		readState(2, 1, "reserved")
		t278AssertFreshEmpty(t, f, tokenB)
		if bridgeDir != "" {
			var sameAddress bool
			if err := f.pool.QueryRow(f.ctx, "SELECT address=$2 FROM nodes WHERE id=$1", x.node, relayAddress).Scan(&sameAddress); err != nil || !sameAddress {
				t.Fatal("entry relay address changed after migration inventory")
			}
			t276RunBridge(t, f, x, assignmentA, personal, bridgeDir)
			readState(2, 1, "reserved")
			assertDedicatedOperatorAssignment(t, f, assignmentB, 2, false)
			afterWithdrawal := t276ReadDedicatedReservation(t, f, assignmentB, productB, x.userB, dedicatedNode, candidate, dedicatedPublic)
			if afterWithdrawal.id != dedicated.id || !afterWithdrawal.expires.Equal(dedicated.expires) || !afterWithdrawal.updated.Equal(dedicated.updated) {
				t.Fatal("personal withdrawal changed B's dedicated lease identity, term, or revision timestamp")
			}
			assertDedicatedOperatorEvents(t, f, assignmentB, 1)
			assertAccounts()
		}
	})
}

func t276CreateLeaseProduct(t *testing.T, f productAccessOperator, product, assignment, user, binding uuid.UUID) {
	t.Helper()
	status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+product.String(), map[string]any{
		"expectedVersion": 0, "bindingIds": []string{binding.String()},
	}, f.origin)
	if status != http.StatusOK || mapInt64(body, "version") != 1 || mapString(body, "status") != "queued" {
		t.Fatalf("create migration lease product: HTTP %d or incorrect revision", status)
	}
	status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignment.String(), map[string]any{
		"expectedVersion": 0, "productId": product.String(), "userId": user.String(), "denied": false, "revoked": false,
	}, f.origin)
	if status != http.StatusOK || mapInt64(body, "version") != 1 || mapString(body, "status") != "queued" {
		t.Fatalf("create migration lease assignment: HTTP %d or incorrect revision", status)
	}
}

func t276AssertLeaseInventory(t *testing.T, f productAccessOperator, node uuid.UUID, id, publicIP string) {
	t.Helper()
	inv, found, err := addressinventory.New(f.pool).Read(f.ctx, node, time.Now().UTC())
	if err != nil || !found || inv.Status != "ready" || len(inv.Addresses) != 1 {
		t.Fatal("migration lease requires one address in a ready inventory")
	}
	a := inv.Addresses[0]
	if !a.Up || a.Kind != "host" || a.State != "confirmed" || a.ID != id || a.PublicIP != publicIP {
		t.Fatal("migration lease address does not match confirmed inventory")
	}
}

type t276DedicatedReservation struct {
	id               uuid.UUID
	expires, updated time.Time
}

func t276ReadDedicatedReservation(t *testing.T, f productAccessOperator, assignment, product, user, node, candidate uuid.UUID, publicIP string) t276DedicatedReservation {
	t.Helper()
	assertDedicatedOperatorLeaseCount(t, f, user, product, node, 1, "reserved")
	var out t276DedicatedReservation
	err := f.pool.QueryRow(f.ctx, `SELECT l.id,l.expires_at,l.updated_at
		FROM panel.product_access_assignments a JOIN panel.exit_leases l ON l.id=a.lease_id
		WHERE a.id=$1 AND a.product_id=$2 AND a.user_id=$3 AND a.squad_id IS NULL
			AND a.version=2 AND NOT a.denied AND NOT a.revoked AND a.lease_version=1
			AND l.operation_key=$4 AND l.resource_scope='dedicated_node' AND l.state='reserved'
			AND l.version=a.lease_version AND l.product=$2::uuid::text AND l.user_id=$3::uuid::text
			AND l.owner_id=l.user_id AND l.node_id=$5 AND l.candidate_id=$6
			AND l.protocol='xray' AND host(l.public_ip)=$7 AND l.external_ip IS NULL`,
		assignment, product, user, "dedicated-node:"+assignment.String(), node.String(), candidate.String(), publicIP).
		Scan(&out.id, &out.expires, &out.updated)
	if err != nil || out.id == uuid.Nil || !out.expires.After(time.Now()) {
		t.Fatal("SQL did not confirm the reserved migration dedicated lease and exact owner")
	}
	return out
}

func t276AssertLeaseOwners(t *testing.T, f productAccessOperator, x productAccessFixture, productA, productB, dedicatedNode, dedicatedID uuid.UUID, personal exitrights.Lease) {
	t.Helper()
	var total, ownedPersonal, ownedDedicated int
	err := f.pool.QueryRow(f.ctx, `SELECT count(*),
		count(*) FILTER (WHERE operation_key=$3 AND id::text=$4 AND user_id=$1 AND owner_id=$1 AND node_id=$5
			AND product=$6 AND resource_scope='personal' AND protocol='xray' AND state='active'
			AND host(public_ip)=$7 AND host(external_ip)=$7),
		count(*) FILTER (WHERE id=$8 AND user_id=$2 AND owner_id=$2 AND node_id=$9
			AND product=$10 AND resource_scope='dedicated_node' AND protocol='xray' AND state='reserved')
		FROM panel.exit_leases WHERE user_id IN ($1,$2) OR owner_id IN ($1,$2)
			OR product IN ($6,$10) OR node_id IN ($5,$9)`,
		x.userA.String(), x.userB.String(), personal.OperationKey,
		personal.ID, x.node.String(), productA.String(), personal.PublicIP, dedicatedID, dedicatedNode.String(), productB.String()).
		Scan(&total, &ownedPersonal, &ownedDedicated)
	if err != nil || total != 2 || ownedPersonal != 1 || ownedDedicated != 1 {
		t.Fatal("migration fixture did not retain exactly two node- and owner-isolated leases")
	}
}
