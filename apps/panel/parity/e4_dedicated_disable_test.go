package parity_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// Only for inventory, topology and contention fixtures. Actual receipt
// issuance runs through the worker in TestE4DedicatedRetirementPostgres.
func seedDedicatedRetirement(t *testing.T, f productAccessOperator, node uuid.UUID) {
	t.Helper()
	var ok bool
	if err := f.pool.QueryRow(f.ctx, `WITH applied AS (
 UPDATE nodes SET desired_revision=1,applied_revision=1,config_changed_at=now(),last_inbound_sync_at=now()
 WHERE id=$1 AND desired_revision=0 AND applied_revision=0
 AND NOT EXISTS (SELECT FROM profile_node_bindings WHERE node_id=$1 AND enabled)
 RETURNING id,applied_revision,address,last_inbound_sync_at
) INSERT INTO panel.inbound_retirements(node_id,revision,target,built_at,generation)
 SELECT a.id,a.applied_revision,a.address,a.last_inbound_sync_at,i.generation
 FROM applied a JOIN panel.node_address_inventory i ON i.node_id=a.id RETURNING true`, node).Scan(&ok); err != nil || !ok {
		t.Fatal("dedicated empty fixture without retirement")
	}
	f.cleanup(func() { f.exec("DELETE FROM panel.inbound_retirements WHERE node_id=$1", node) })
}

// Operator writes are real. Model a late previous ACK and a rejected current
// apply with the same revision queries used by the inbound worker. An empty
// catalog on its own cannot prove the listener was retired.
func checkDedicatedDisable(t *testing.T, f productAccessOperator, node, binding uuid.UUID, input exitrights.LeaseRequest) {
	t.Helper()
	f.cleanup(func() {
		f.exec("DELETE FROM panel.inbound_retirements WHERE node_id=$1", node)
		f.exec("DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String())
	})
	q := sqlcgen.New(f.pool)
	prior, err := q.BumpInboundRevision(f.ctx, node)
	if err != nil || prior < 1 {
		t.Fatal("stage pending revision")
	}
	status, _ := f.request(t, true, http.MethodPut, "/api/bindings/"+binding.String(), map[string]any{"enabled": false}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("binding disable status=%d", status)
	}
	var revision int64
	if err = f.pool.QueryRow(f.ctx, `SELECT desired_revision FROM nodes WHERE id=$1 AND EXISTS (SELECT FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$2)`, node, node.String()).Scan(&revision); err != nil || revision != prior+1 {
		t.Fatal("binding disable did not request a new revision")
	}
	blocked := func() {
		t.Helper()
		if _, err := exitrights.NewStore(f.pool).ReserveDedicated(f.ctx, input); !errors.Is(err, exitrights.ErrLeaseConflict) {
			t.Fatal("dedicated reservation without confirmed listener removal")
		}
		assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)
	}
	confirm := func(v int64) {
		t.Helper()
		rows, err := q.ConfirmInboundRevision(f.ctx, sqlcgen.ConfirmInboundRevisionParams{NodeID: node, Revision: v, BuiltAt: time.Now().UTC()})
		if err != nil || rows != 1 {
			t.Fatal("inbound confirmation fixture failed")
		}
	}
	blocked()
	confirm(prior)
	blocked()
	err = q.RefuseInboundRevision(f.ctx, sqlcgen.RefuseInboundRevisionParams{NodeID: node, Revision: revision, Problem: []byte(`{"code":"fixture-rejected"}`)})
	if err != nil {
		t.Fatal("inbound failure fixture refused")
	}
	blocked()
	confirm(revision)
	// Legacy agents could acknowledge an empty drawing while the old
	// daemon still served. Matching revision counters alone cannot sell it.
	blocked()
	var target string
	var stamp time.Time
	var generation uuid.UUID
	if err := f.pool.QueryRow(f.ctx, "SELECT address,last_inbound_sync_at,i.generation FROM nodes n JOIN panel.node_address_inventory i ON i.node_id=n.id WHERE n.id=$1", node).Scan(&target, &stamp, &generation); err != nil {
		t.Fatal("missing retirement target")
	}
	record := func(v int64, address string, built time.Time) {
		t.Helper()
		if err := q.RecordInboundRetirement(f.ctx, sqlcgen.RecordInboundRetirementParams{
			NodeID: node, Revision: v, Target: address, BuiltAt: built, Generation: generation,
		}); err != nil {
			t.Fatal("record retirement proof")
		}
	}
	record(prior, target, stamp)
	blocked()
	record(revision, "127.0.0.1:41113", stamp)
	blocked()
	record(revision, target, stamp.Add(-time.Second))
	blocked()
	record(revision, target, stamp)
}
