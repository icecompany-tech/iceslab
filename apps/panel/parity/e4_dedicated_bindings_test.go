package parity_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/jackc/pgx/v5/pgconn"
)

// checkDedicatedBindings checks the parity contract for ordinary Xray
// bindings on a node that is being reserved as a dedicated VPS. Ordinary
// bindings are not client-facing dedicated grants and must block the reserve
// until explicitly disabled.
func checkDedicatedBindings(t *testing.T, f productAccessOperator, disable func(*testing.T, productAccessOperator, uuid.UUID, uuid.UUID, exitrights.LeaseRequest)) {
	t.Helper()
	dedicatedNode, independentNode := uuid.New(), uuid.New()
	ordinaryProfile, ordinaryBinding, ordinaryHost := uuid.New(), uuid.New(), uuid.New()
	secondProfile, secondBinding := uuid.New(), uuid.New()
	independentProfile, independentBinding, independentHost := uuid.New(), uuid.New(), uuid.New()
	owner := uuid.New()
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,'t09i-dedicated-binding-node','127.0.0.1:41111','online',decode('00','hex'),now()),
      ($2,'t09i-independent-binding-node','127.0.0.1:41112','online',decode('00','hex'),now())`, dedicatedNode, independentNode)
	f.exec(`INSERT INTO profiles(id,name,protocol,config,enabled)
VALUES($1,'t09i-ordinary-profile','xray','{"subprotocol":"vless","security":"none"}',true),
      ($2,'t09i-second-profile','xray','{"subprotocol":"vless","security":"none"}',true),
      ($3,'t09i-independent-profile','xray','{"subprotocol":"vless","security":"none"}',true)`, ordinaryProfile, secondProfile, independentProfile)
	f.exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port,transport)
VALUES($1,$2,$3,true,41111,'tcp')`, ordinaryBinding, ordinaryProfile, dedicatedNode)
	f.exec("INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,'t09i-ordinary',now())", ordinaryHost, ordinaryBinding)
	f.cleanup(func() {
		f.exec("DELETE FROM hosts WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{ordinaryBinding, secondBinding, independentBinding})
		f.exec("DELETE FROM profile_node_bindings WHERE id = ANY($1::uuid[])", []uuid.UUID{ordinaryBinding, secondBinding, independentBinding})
		f.exec("DELETE FROM profiles WHERE id = ANY($1::uuid[])", []uuid.UUID{ordinaryProfile, secondProfile, independentProfile})
		f.exec("DELETE FROM panel.node_address_inventory WHERE node_id = ANY($1::uuid[])", []uuid.UUID{dedicatedNode, independentNode})
		f.exec("DELETE FROM nodes WHERE id = ANY($1::uuid[])", []uuid.UUID{dedicatedNode, independentNode})
	})

	seedDedicatedBindingInventory(t, f, dedicatedNode)
	previewPath := "/api/product-access/dedicated-nodes/" + dedicatedNode.String() + "/preview"
	status, body := f.request(t, true, http.MethodGet, previewPath, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("dedicated preview with ordinary binding: HTTP %d (%s)", status, responseError(body))
	}
	if mapInt64(productAccessRoot(body), "ordinaryBindings") != 1 {
		t.Fatal("dedicated preview did not count the enabled ordinary binding")
	}

	input := dedicatedInheritanceRequest(dedicatedNode, owner, time.Now().UTC())
	input.OperationKey = "t09i-dedicated-binding-" + uuid.NewString()
	if _, err := exitrights.NewStore(f.pool).ReserveDedicated(f.ctx, input); !errors.Is(err, exitrights.ErrLeaseConflict) {
		t.Fatalf("ReserveDedicated with ordinary binding error=%v, want ErrLeaseConflict", err)
	}
	assertDedicatedInheritanceLeaseCount(t, f, input.OperationKey, 0)

	disable(t, f, dedicatedNode, ordinaryBinding, input)
	status, body = f.request(t, true, http.MethodGet, previewPath, nil, f.origin)
	if status != http.StatusOK || mapInt64(productAccessRoot(body), "ordinaryBindings") != 0 {
		t.Fatal("disabled ordinary binding remained in dedicated preview")
	}
	dedicatedLease, err := exitrights.NewStore(f.pool).ReserveDedicated(f.ctx, input)
	if err != nil || dedicatedLease.State != exitrights.LeaseReserved {
		t.Fatalf("ReserveDedicated after ordinary binding removal: state=%s err=%v", dedicatedLease.State, err)
	}
	f.cleanup(func() { f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", input.OperationKey) })

	status, body = f.request(t, true, http.MethodGet, previewPath, nil, f.origin)
	if status != http.StatusOK || mapInt64(productAccessRoot(body), "dedicatedLeases") != 1 {
		t.Fatal("dedicated preview did not expose the reserved lease")
	}

	checkDedicatedBindingHTTP(t, f, dedicatedNode, ordinaryBinding, secondProfile)
	checkDedicatedActivationFence(t, f, dedicatedNode, input.OperationKey)
	checkDedicatedActivationWait(t, f, dedicatedNode, input.OperationKey)

	// Re-enabling the ordinary binding or creating another enabled binding on
	// the captured node must fail atomically at the schema constraint.
	expectDedicatedBindingConflict(t, f, "UPDATE profile_node_bindings SET enabled=true WHERE id=$1", ordinaryBinding)
	expectDedicatedBindingConflict(t, f, `INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port,transport)
VALUES($1,$2,$3,true,41113,'tcp')`, secondBinding, secondProfile, dedicatedNode)

	// A separate node remains available while the dedicated node is held.
	independentTx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal("begin independent binding transaction")
	}
	if _, err := independentTx.Exec(f.ctx, `INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port,transport)
VALUES($1,$2,$3,true,41112,'tcp')`, independentBinding, independentProfile, independentNode); err != nil {
		_ = independentTx.Rollback(f.ctx)
		t.Fatal("independent node binding was affected by dedicated reservation")
	}
	if err := independentTx.Commit(f.ctx); err != nil {
		t.Fatal("commit independent binding")
	}
	f.exec("INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,'t09i-independent',now())", independentHost, independentBinding)
}

// Exercise the schema in rolled-back transactions. An old reservation
// must not turn into an active lease without current retirement evidence.
// Withdrawal must stay possible even if that evidence has gone missing.
func checkDedicatedActivationFence(t *testing.T, f productAccessOperator, node uuid.UUID, key string) {
	t.Helper()
	for _, state := range []string{"applying", "active", "withdrawing"} {
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal("activation transaction")
		}
		defer func() { _ = tx.Rollback(f.ctx) }()
		if state == "active" {
			if _, err = tx.Exec(f.ctx, "UPDATE panel.exit_leases SET state='applying' WHERE operation_key=$1", key); err != nil {
				t.Fatal("stage current reservation")
			}
		}
		tag, err := tx.Exec(f.ctx, "DELETE FROM panel.inbound_retirements WHERE node_id=$1", node)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatal("expected one current receipt")
		}
		tag, err = tx.Exec(f.ctx, "UPDATE panel.exit_leases SET state=$1 WHERE operation_key=$2", state, key)
		var pg *pgconn.PgError
		if state == "withdrawing" {
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatal("cleanup blocked without receipt")
			}
		} else if !errors.As(err, &pg) || pg.Code != "23505" || pg.ConstraintName != "dedicated_node_retirement_required" {
			t.Fatalf("dedicated %s without current retirement was not fenced", state)
		}
		if err := tx.Rollback(f.ctx); err != nil {
			t.Fatal("activation rollback")
		}
	}
}

func seedDedicatedBindingInventory(t *testing.T, f productAccessOperator, dedicatedNode uuid.UUID) {
	t.Helper()
	address := batchRecoveryAddress{
		ID: exitrights.StableAddressID(dedicatedNode, "eth0", "10.80.0.11"), LocalIP: "10.80.0.11", Interface: "eth0", PublicIP: "208.67.218.40",
	}
	saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{address})
}

func expectDedicatedBindingConflict(t *testing.T, f productAccessOperator, query string, args ...any) {
	t.Helper()
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal("begin dedicated binding conflict transaction")
	}
	_, err = tx.Exec(f.ctx, query, args...)
	_ = tx.Rollback(f.ctx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "dedicated_node_binding_conflict" {
		t.Fatal("dedicated binding mutation did not return 23505 dedicated_node_binding_conflict")
	}
}
