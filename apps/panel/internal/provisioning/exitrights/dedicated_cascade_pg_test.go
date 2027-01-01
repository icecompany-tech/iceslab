package exitrights

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// checkDedicatedCascade is called by the fresh, migrated T09 fixture. It keeps
// the cascade and lease identities synthetic and exercises the actual Store and
// PostgreSQL tables; the concurrent caller is deliberately outside this helper.
func checkDedicatedCascade(t *testing.T, ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	t.Helper()
	entry, transit, dedicated, neighbor := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	enabledCascade, disabledCascade := uuid.New(), uuid.New()
	enabledPosition0, enabledPosition1, enabledDirection := uuid.New(), uuid.New(), uuid.New()
	disabledPosition0, disabledPosition1 := uuid.New(), uuid.New()
	enabledName, disabledName := "dedicated-cascade-"+enabledCascade.String(), "disabled-cascade-"+disabledCascade.String()
	firstOperation, secondOperation, neighborOperation := "dedicated-cascade-first-"+dedicated.String(), "dedicated-cascade-second-"+dedicated.String(), "dedicated-cascade-neighbor-"+neighbor.String()

	defer func() {
		cleanup := context.Background()
		if _, err := pool.Exec(cleanup, "DELETE FROM panel.exit_leases WHERE operation_key=ANY($1::text[])", []string{firstOperation, secondOperation, neighborOperation}); err != nil {
			t.Errorf("cleanup leases: %v", err)
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM cascades WHERE id=ANY($1::uuid[])", []uuid.UUID{enabledCascade, disabledCascade}); err != nil {
			t.Errorf("cleanup cascades: %v", err)
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM panel.node_address_inventory WHERE node_id=ANY($1::uuid[])", []uuid.UUID{entry, transit, dedicated, neighbor}); err != nil {
			t.Error("cleanup transit generation fixtures")
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM panel.inbound_retirements WHERE node_id=ANY($1::uuid[])", []uuid.UUID{entry, transit, dedicated, neighbor}); err != nil {
			t.Error("cleanup retirement fixtures")
		}
		if _, err := pool.Exec(cleanup, "DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{entry, transit, dedicated, neighbor}); err != nil {
			t.Errorf("cleanup nodes: %v", err)
		}
	}()

	for _, node := range []uuid.UUID{entry, transit, dedicated, neighbor} {
		if _, err := pool.Exec(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
VALUES($1,$2,$2,'fixture',now())`, node, node.String()+".test"); err != nil {
			t.Fatal(err)
		}
		seedDedicatedTransitReceipt(t, ctx, pool, node)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,$2,true,now())`, enabledCascade, enabledName); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol,link_protocol)
VALUES($1,$3,0,'xray','vless'),($2,$3,1,NULL,'vless')`, enabledPosition0, enabledPosition1, enabledCascade); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2),($3,$4)`, enabledPosition0, entry, enabledPosition1, transit); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cascade_directions(id,cascade_id,tag) VALUES($1,$2,1)`, enabledDirection, enabledCascade); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)`, enabledDirection, neighbor); err != nil {
		t.Fatal(err)
	}

	// An enabled transit node must refuse a dedicated lease before either the
	// lease row or its node lock is committed.
	first := dedicatedCascadeLease(firstOperation, transit, uuid.New(), "8.8.8.8", now)
	if _, err := NewStore(pool).Reserve(ctx, first); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("dedicated lease on enabled transit node was accepted: %v", err)
	}
	var clean bool
	if err := pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM panel.exit_leases WHERE operation_key=$1)
AND NOT EXISTS (SELECT FROM panel.exit_lease_node_locks WHERE node_id=$2)`, firstOperation, transit.String()).Scan(&clean); err != nil || !clean {
		t.Fatalf("rejected transit lease left durable state: %v", err)
	}

	// A fresh dedicated node is valid on its own, but attaching it as transit
	// to an enabled cascade must fail with the agreed constraint and rollback.
	second := dedicatedCascadeLease(secondOperation, dedicated, uuid.New(), "8.8.4.4", now)
	if _, err := NewStore(pool).Reserve(ctx, second); err != nil {
		t.Fatalf("fresh dedicated node reservation: %v", err)
	}
	position := uuid.New()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, insertErr := tx.Exec(ctx, `INSERT INTO cascade_positions(id,cascade_id,position,link_protocol) VALUES($1,$2,2,'vless')`, position, enabledCascade)
	if insertErr == nil {
		_, insertErr = tx.Exec(ctx, `INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)`, position, dedicated)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertDedicatedCascadeConstraint(t, insertErr, "adding dedicated node as enabled transit")

	// The conflict is node-scoped: an unrelated node can be added to the
	// enabled topology and an unrelated personal lease remains sellable.
	neighborPosition := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO cascade_positions(id,cascade_id,position,link_protocol) VALUES($1,$2,3,'vless')`, neighborPosition, enabledCascade); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)`, neighborPosition, neighbor); err != nil {
		t.Fatal(err)
	}
	neighborInput := leaseTestInput(neighborOperation, "neighbor-"+neighbor.String(), now)
	neighborInput.Candidate = testCandidate("neighbor-"+neighbor.String(), "neighbor-pool", ScopePersonal)
	neighborInput.Candidate.OwnerID = neighborInput.Request.UserID
	neighborInput.Candidate.NodeID = neighbor.String()
	neighborInput.Candidate.PublicIP = "1.1.1.200"
	neighborInput.Request.PoolID = neighborInput.Candidate.PoolID
	neighborInput.Request.ACL = ACL{PersonalProducts: boolSet(neighborInput.Request.Product), PersonalIDs: boolSet(neighborInput.Candidate.ID)}
	if _, err := NewStore(pool).Reserve(ctx, neighborInput); err != nil {
		t.Fatalf("unrelated personal lease was blocked: %v", err)
	}

	// Disabled topology with no link/tunnel material may be inserted, but
	// activation must be the only failing step.
	if _, err := pool.Exec(ctx, `INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,$2,false,now())`, disabledCascade, disabledName); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol,link_protocol)
VALUES($1,$3,0,'xray','vless'),($2,$3,1,NULL,'vless')`, disabledPosition0, disabledPosition1, disabledCascade); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2),($3,$4)`, disabledPosition0, neighbor, disabledPosition1, dedicated); err != nil {
		t.Fatal(err)
	}
	var materials int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM cascade_links WHERE cascade_id=$1)
+ (SELECT count(*) FROM cascade_tunnels WHERE cascade_id=$1)`, disabledCascade).Scan(&materials); err != nil || materials != 0 {
		t.Fatalf("disabled fixture unexpectedly has materials: %v", err)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, activationErr := tx.Exec(ctx, `UPDATE cascades SET enabled=true,updated_at=now() WHERE id=$1`, disabledCascade)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertDedicatedCascadeConstraint(t, activationErr, "activating disabled cascade with dedicated transit")
	if err := pool.QueryRow(ctx, "SELECT NOT enabled FROM cascades WHERE id=$1", disabledCascade).Scan(&clean); err != nil || !clean {
		t.Fatalf("failed activation changed disabled topology: %v", err)
	}
}

func dedicatedCascadeLease(operation string, node, owner uuid.UUID, publicIP string, now time.Time) LeaseRequest {
	candidate := testCandidate("dedicated-"+node.String(), "dedicated-cascade-pool", ScopeDedicated)
	candidate.NodeID = node.String()
	candidate.OwnerID = owner.String()
	candidate.PublicIP = publicIP
	return LeaseRequest{
		OperationKey: operation,
		Request:      Request{UserID: owner.String(), PoolID: candidate.PoolID, Product: "dedicated-cascade", Protocol: "xray", ACL: ACL{PersonalProducts: boolSet("dedicated-cascade"), DedicatedNodeIDs: boolSet(node.String())}},
		Candidate:    candidate, TTL: time.Minute, Quarantine: time.Minute, Now: now,
	}
}

func assertDedicatedCascadeConstraint(t *testing.T, err error, operation string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "dedicated_node_cascade_conflict" {
		t.Fatalf("%s: error=%v, want 23505 dedicated_node_cascade_conflict", operation, err)
	}
}
