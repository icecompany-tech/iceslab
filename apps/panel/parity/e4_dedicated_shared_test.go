package parity_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func checkDedicatedShared(t *testing.T, f productAccessOperator) {
	t.Helper()
	dedicatedNode, sharedNode := uuid.New(), uuid.New()
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES
($1,'t09f-shared-conflict-dedicated','127.0.0.1:41097','online',decode('00','hex'),now()),
($2,'t09f-shared-conflict-shared','127.0.0.1:41098','online',decode('00','hex'),now())`, dedicatedNode, sharedNode)

	primary := dedicatedNATAddress(dedicatedNode, "eth0", "10.77.0.31", "4.2.2.6")
	overlap := dedicatedNATAddress(dedicatedNode, "eth1", "10.77.0.32", "208.67.222.222")
	dedicated := dedicatedInheritanceRequest(dedicatedNode, uuid.New(), time.Now().UTC())
	dedicated.Quarantine = 10 * time.Millisecond
	dedicated.OperationKey = "t09f-late-shared-" + uuid.NewString()
	const pool, product, protocol = "t09f-late-shared-pool", "t09f-late-shared-product", "xray"
	f.cleanup(func() {
		f.exec("DELETE FROM panel.shared_exit_pools WHERE pool_id=$1", pool)
		f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", dedicated.OperationKey)
		f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=ANY($1::uuid[])", []uuid.UUID{dedicatedNode, sharedNode})
		f.exec("DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{dedicatedNode, sharedNode})
	})

	saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{primary})
	saveBatchRecoveryInventory(t, f, sharedNode, []batchRecoveryAddress{
		dedicatedNATAddress(sharedNode, "eth0", "10.77.1.31", overlap.PublicIP),
	})
	leases := exitrights.NewStore(f.pool)
	seedDedicatedRetirement(t, f, dedicatedNode)
	lease, err := leases.ReserveDedicated(f.ctx, dedicated)
	if err != nil || lease.State != exitrights.LeaseReserved || lease.CandidateID != primary.ID.String() || lease.PublicIP != primary.PublicIP {
		t.Fatal("could not reserve the dedicated node before the overlap")
	}

	squad := uuid.NewString()
	users := [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	allowed := map[string]bool{users[0]: true, users[1]: true, users[2]: true}
	requests := make([]exitrights.Request, 0, len(users))
	for _, user := range users {
		requests = append(requests, exitrights.Request{
			UserID: user, SquadID: squad, PoolID: pool, Product: product, Protocol: protocol,
			ACL: exitrights.ACL{BaseProducts: map[string]bool{product: true}},
		})
	}
	shared := leases.WithSharedAuthorization(func(_ context.Context, _ pgx.Tx, r exitrights.Request) error {
		grant := r.ACL.BaseProducts[product]
		deny := r.ACL.DeniedProducts[product]
		if _, known := allowed[r.UserID]; !known || r.PoolID != pool || r.SquadID != squad ||
			r.Product != product || r.Protocol != protocol || grant == deny || allowed[r.UserID] != grant {
			return exitrights.ErrNoAccess
		}
		return nil
	})

	candidate := exitrights.Candidate{
		ID:     exitrights.StableAddressID(sharedNode, "eth0", "10.77.1.31").String(),
		PoolID: pool, NodeID: sharedNode.String(), PublicIP: overlap.PublicIP, Scope: exitrights.ScopeShared,
		Weight: 1, Capacity: 5, SoftLimit: 5, State: exitrights.AddressConfirmed, Healthy: true, Confirmed: true,
	}
	policy := exitrights.SharedPoolPolicy{PoolID: pool, Defaults: exitrights.SharedLimits{Soft: 5, Hard: 5}}
	state, err := shared.ConfigureSharedPool(f.ctx, pool, 0, []exitrights.Candidate{candidate}, nil, policy)
	if err != nil || state.Revision <= 0 || len(state.Assignments) != 0 || !slices.Equal(state.Candidates, []exitrights.Candidate{candidate}) {
		t.Fatal("could not configure one confirmed shared candidate with capacity five")
	}
	var slots [2]exitrights.Assignment
	for i := range slots {
		slots[i], state, err = shared.AssignSharedState(f.ctx, requests[i])
		if err != nil || slots[i].CandidateID != candidate.ID || slots[i].UserID != users[i] || len(state.Assignments) != i+1 {
			t.Fatal("could not assign the initial shared user")
		}
	}
	beforeObservation := state

	saveBatchRecoveryInventory(t, f, dedicatedNode, []batchRecoveryAddress{primary, overlap})
	beforeRefusal, err := shared.ReadSharedPool(f.ctx, pool)
	if err != nil || !slices.Equal(beforeRefusal.Assignments, beforeObservation.Assignments) {
		t.Fatal("the late observation changed existing shared assignments")
	}
	if row, _, err := shared.AssignSharedState(f.ctx, requests[2]); err == nil || row != (exitrights.Assignment{}) {
		t.Error("new shared assignment was accepted after the address became dedicated")
	}
	_, err = f.pool.Exec(f.ctx, `INSERT INTO panel.shared_exit_assignments
(pool_id,user_id,squad_id,product,candidate_id) VALUES($1,$2,$3,$4,$5)`,
		pool, users[2], squad, product, candidate.ID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "dedicated_address_claim_conflict" {
		t.Error("direct shared assignment did not return 23505 dedicated_address_claim_conflict")
	}
	state, err = shared.ReadSharedPool(f.ctx, pool)
	isolated := candidate
	isolated.Healthy, isolated.DedicatedConflict = false, true
	if err != nil || !slices.Equal(state.Candidates, []exitrights.Candidate{isolated}) {
		t.Fatal("the overlapping shared candidate was not isolated")
	}
	if state.Revision != beforeRefusal.Revision || !state.NextBatchAt.Equal(beforeRefusal.NextBatchAt) ||
		!slices.Equal(state.Candidates, beforeRefusal.Candidates) || !slices.Equal(state.Assignments, beforeRefusal.Assignments) {
		t.Fatal("refused shared assignments changed pool state")
	}

	for i, slot := range slots {
		allowed[slot.UserID] = false
		denial := requests[i]
		denial.ACL = exitrights.ACL{DeniedProducts: map[string]bool{product: true}}
		priorRevision := state.Revision
		state, err = shared.RevokeShared(f.ctx, pool, priorRevision, []exitrights.Assignment{slot}, []exitrights.Request{denial})
		if err != nil || state.Revision != priorRevision+1 || !slices.Equal(state.Assignments, slots[i+1:]) ||
			!slices.Equal(state.Candidates, []exitrights.Candidate{isolated}) {
			t.Fatalf("revoke %d did not preserve the exact remaining shared assignments", i+1)
		}
	}
	checkReleasedRecovery(t, f, shared, lease, requests[2], state.Revision, sharedNode, dedicatedNode, primary)
}
