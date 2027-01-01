package parity_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

func TestE4DedicatedCascadePostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		f.login(t)
		entry, occupied, free, exit := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		nodes := []uuid.UUID{entry, occupied, free, exit}
		for i, address := range []string{"192.0.2.11:3333", "192.0.2.12:3333", "192.0.2.13:3333", "192.0.2.14:3333"} {
			node := nodes[i]
			f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,$2,$3,'online',decode('00','hex'),now())`, node, "t09-"+node.String(), address)
		}

		saveBatchRecoveryInventory(t, f, occupied, []batchRecoveryAddress{dedicatedNATAddress(occupied, "eth0", "10.82.0.44", "8.8.4.4")})
		f.cleanup(func() { f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", occupied) })
		seedDedicatedRetirement(t, f, occupied)
		const pool, product = "t09-dedicated-pool", "t09-dedicated-product"
		owner := uuid.NewString()
		lease, err := exitrights.NewStore(f.pool).Reserve(f.ctx, exitrights.LeaseRequest{
			OperationKey: uuid.NewString(), Now: time.Now().UTC(), TTL: 5 * time.Minute, Quarantine: time.Minute,
			Request: exitrights.Request{
				UserID: owner, PoolID: pool, Product: product, Protocol: "xray",
				ACL: exitrights.ACL{
					PersonalProducts: map[string]bool{product: true},
					DedicatedNodeIDs: map[string]bool{occupied.String(): true},
				},
			},
			Candidate: exitrights.Candidate{
				ID: uuid.NewString(), PoolID: pool, NodeID: occupied.String(), OwnerID: owner,
				// The allocator requires public address syntax. This is a database-only fixture.
				PublicIP: "8.8.4.4", Scope: exitrights.ScopeDedicated, State: exitrights.AddressConfirmed,
				Weight: 1, Capacity: 1, Healthy: true, Confirmed: true,
			},
		})
		if err != nil || lease.State != exitrights.LeaseReserved {
			t.Fatal("could not reserve synthetic dedicated node", err)
		}
		var held bool
		if err := f.pool.QueryRow(f.ctx, `
SELECT EXISTS (SELECT FROM panel.exit_leases l
JOIN panel.exit_lease_node_locks n ON n.lease_id=l.id AND n.node_id=l.node_id
WHERE l.operation_key=$1 AND l.node_id=$2 AND l.resource_scope='dedicated_node'
  AND l.state='reserved' AND n.dedicated)`, lease.OperationKey, occupied.String()).Scan(&held); err != nil || !held {
			t.Fatal("dedicated reservation and node lock were not persisted")
		}

		const path = "/api/cascades"
		rejectedName, controlName := "t09-blocked-"+uuid.NewString(), "t09-neighbor-"+uuid.NewString()
		before := readDedicatedCascadeEffects(t, f, nodes)
		status, body := f.request(t, true, http.MethodPost, path, dedicatedCascadePayload(rejectedName, entry, occupied, exit), f.origin)
		if status != http.StatusConflict || body["error"] != "DEDICATED_NODE_CONFLICT" {
			t.Fatalf("create on dedicated transit: HTTP %d, want 409 DEDICATED_NODE_CONFLICT", status)
		}
		if after := readDedicatedCascadeEffects(t, f, nodes); after != before {
			t.Fatalf("rejected creation changed topology, material, inbound revisions or jobs: before=%+v after=%+v", before, after)
		}

		status, body = f.request(t, true, http.MethodPost, path, dedicatedCascadePayload(controlName, entry, free, exit), f.origin)
		rawID, _ := body["id"].(string)
		id, err := uuid.Parse(rawID)
		if status != http.StatusCreated || err != nil || id == uuid.Nil || body["name"] != controlName {
			t.Fatalf("create on free transit: HTTP %d, want 201 with persisted cascade identity", status)
		}
		var correct bool
		if err := f.pool.QueryRow(f.ctx, `
SELECT EXISTS (SELECT FROM cascades WHERE id=$1 AND name=$2 AND enabled)
   AND NOT EXISTS (SELECT FROM cascades WHERE name=$3)
   AND (SELECT count(*) FROM cascade_links
        WHERE cascade_id=$1 AND protocol='vless' AND
          ((from_node_id=$4 AND to_node_id=$5) OR (from_node_id=$5 AND to_node_id=$6)))=2
   AND (SELECT count(*) FROM nodes n
        WHERE n.id IN ($4,$5,$6) AND n.desired_revision=1 AND EXISTS (
          SELECT FROM panel.river_job j WHERE j.kind='apply_node_inbounds'
            AND j.args->>'nodeId'=n.id::text AND j.args->>'requestedRevision'='1'))=3
   AND EXISTS (SELECT FROM nodes WHERE id=$7 AND desired_revision=1 AND applied_revision=1)
   AND NOT EXISTS (SELECT FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$7::uuid::text)
`, id, controlName, rejectedName, entry, free, exit, occupied).Scan(&correct); err != nil || !correct {
			t.Fatal("neighbor creation did not persist the expected links and inbound jobs")
		}
		checkDedicatedPreview(t, f, occupied, free, exit)
		checkDedicatedInventory(t, f)
		checkDedicatedBindings(t, f, checkDedicatedDisable)
		checkDedicatedNAT(t, f)
		checkDedicatedInheritance(t, f)
		checkDedicatedWait(t, f, true)
		checkDedicatedWait(t, f, false)
		checkDedicatedShared(t, f)
		checkDedicatedRecovery(t, f)
	})
}

func dedicatedCascadePayload(name string, entry, transit, exit uuid.UUID) map[string]any {
	return map[string]any{
		"name": name, "mode": "chain", "enabled": true,
		"positions": []map[string]any{
			{"position": 0, "nodeIds": []uuid.UUID{entry}, "entryProtocol": "xray", "linkProtocol": "vless"},
			{"position": 1, "nodeIds": []uuid.UUID{transit}, "linkProtocol": "vless"},
		},
		"directions": []map[string]any{{"nodeIds": []uuid.UUID{exit}}},
	}
}

type dedicatedCascadeEffects struct {
	cascades, topology, materials, revisions, jobs int64
}

func readDedicatedCascadeEffects(t *testing.T, f productAccessOperator, nodes []uuid.UUID) dedicatedCascadeEffects {
	t.Helper()
	var s dedicatedCascadeEffects
	if err := f.pool.QueryRow(f.ctx, `
SELECT (SELECT count(*) FROM cascades),
       (SELECT count(*) FROM cascade_hops)
         + (SELECT count(*) FROM cascade_positions)
         + (SELECT count(*) FROM cascade_position_nodes)
         + (SELECT count(*) FROM cascade_directions)
         + (SELECT count(*) FROM cascade_direction_nodes),
       (SELECT count(*) FROM cascade_links)
         + (SELECT count(*) FROM cascade_tunnels)
         + (SELECT count(*) FROM cascade_hops WHERE link_config IS NOT NULL)
         + (SELECT count(*) FROM panel.gre_links),
       (SELECT COALESCE(sum(desired_revision),0)::bigint FROM nodes WHERE id=ANY($1::uuid[])),
       (SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds'
        AND (args->>'nodeId')::uuid=ANY($1::uuid[]))
`, nodes).Scan(&s.cascades, &s.topology, &s.materials, &s.revisions, &s.jobs); err != nil {
		t.Fatal("could not read isolated cascade effects")
	}
	return s
}
