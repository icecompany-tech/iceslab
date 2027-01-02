package parity_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/jackc/pgx/v5/pgconn"
)

func checkDedicatedNAT(t *testing.T, f productAccessOperator) {
	t.Helper()
	node, other := uuid.New(), uuid.New()
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES
($1,'t09f-dedicated','127.0.0.1:41095','online',decode('00','hex'),now()),
($2,'t09f-other','127.0.0.1:41096','online',decode('00','hex'),now())`, node, other)
	f.cleanup(func() {
		f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", node)
		f.exec("DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{node, other})
	})

	owner, otherOwner := uuid.New(), uuid.NewString()
	primary := dedicatedNATAddress(node, "eth0", "10.77.0.21", "4.2.2.1")
	secondary := dedicatedNATAddress(node, "eth1", "10.77.0.22", "4.2.2.2")
	added := dedicatedNATAddress(node, "eth2", "10.77.0.23", "4.2.2.3")
	dedicated := dedicatedInheritanceRequest(node, owner, time.Now().UTC())
	dedicated.OperationKey = "t09f-dedicated-" + uuid.NewString()
	dedicated.Quarantine = 10 * time.Millisecond
	dedicated.Candidate.ID = primary.ID.String()

	const pool, product = "t09f-nat-pool", "t09f-nat-product"
	personal := func(address batchRecoveryAddress) exitrights.LeaseRequest {
		id := exitrights.StableAddressID(other, address.Interface, address.LocalIP).String()
		return exitrights.LeaseRequest{
			OperationKey: "t09f-personal-" + id, TTL: 5 * time.Minute, Quarantine: 10 * time.Millisecond,
			Request: exitrights.Request{
				UserID: otherOwner, PoolID: pool, Product: product, Protocol: "xray",
				ACL: exitrights.ACL{PersonalProducts: map[string]bool{product: true}, PersonalIDs: map[string]bool{id: true}},
			},
			Candidate: exitrights.Candidate{
				ID: id, PoolID: pool, NodeID: other.String(), OwnerID: otherOwner, PublicIP: address.PublicIP,
				Scope: exitrights.ScopePersonal, State: exitrights.AddressConfirmed, Healthy: true, Confirmed: true,
				Weight: 1, Capacity: 1,
			},
		}
	}
	second, third := personal(secondary), personal(added)
	f.exec("INSERT INTO panel.shared_exit_pools(pool_id) VALUES($1)", pool)
	f.cleanup(func() {
		f.exec("DELETE FROM panel.shared_exit_pools WHERE pool_id=$1", pool)
		f.exec("DELETE FROM panel.exit_leases WHERE operation_key=ANY($1::text[])",
			[]string{dedicated.OperationKey, second.OperationKey, third.OperationKey})
	})

	store := exitrights.NewStore(f.pool)
	assertBlocked := func(stage string, request exitrights.LeaseRequest) {
		t.Helper()
		if _, err := store.Reserve(f.ctx, request); !errors.Is(err, exitrights.ErrLeaseConflict) {
			t.Fatalf("%s: secondary address personal reservation did not return ErrLeaseConflict", stage)
		}
		_, err := f.pool.Exec(f.ctx, `INSERT INTO panel.shared_exit_candidates
(pool_id,candidate_id,node_id,public_ip,group_id,weight,capacity,soft_limit,healthy,confirmed)
VALUES($1,$2,$3,$4::text::inet,'',1,1,1,true,true)`,
			pool, request.Candidate.ID, other.String(), request.Candidate.PublicIP)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "dedicated_address_claim_conflict" {
			t.Fatalf("%s: secondary address shared insert did not return 23505 dedicated_address_claim_conflict", stage)
		}
		assertDedicatedInheritanceLeaseCount(t, f, request.OperationKey, 0)
	}

	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{primary, secondary})
	seedDedicatedRetirement(t, f, node)
	lease, err := store.ReserveDedicated(f.ctx, dedicated)
	if err != nil || lease.State != exitrights.LeaseReserved || lease.CandidateID != primary.ID.String() || lease.PublicIP != primary.PublicIP {
		t.Fatal("dedicated reservation did not select the explicit initial primary")
	}
	assertBlocked("initial inventory", second)

	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{primary, secondary, added})
	assertBlocked("expanded inventory, original secondary", second)
	assertBlocked("expanded inventory, added secondary", third)

	saveBatchRecoveryInventory(t, f, node, []batchRecoveryAddress{primary})
	store = exitrights.NewStore(f.pool)
	assertBlocked("saved claim after disappearance and Store recreation", second)
	assertBlocked("added claim after disappearance and Store recreation", third)

	action := func() exitrights.LeaseAction {
		return exitrights.LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}
	}
	lease, err = store.Revoke(f.ctx, action())
	if err != nil || lease.State != exitrights.LeaseWithdrawing {
		t.Fatal("could not revoke the dedicated reservation")
	}
	assertBlocked("after revoke", second)
	for _, side := range []exitrights.LeaseSide{exitrights.LeaseSideEntry, exitrights.LeaseSideExit} {
		lease, err = store.Cleanup(f.ctx, exitrights.CleanupReceipt{
			LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: side,
			PublicIP: lease.PublicIP, SessionsClosed: true, ForwardsClosed: true,
		})
		if err != nil {
			t.Fatalf("could not record dedicated cleanup on %s", side)
		}
		assertBlocked("after "+string(side)+" cleanup", second)
	}
	if lease.State != exitrights.LeaseQuarantine || lease.QuarantineUntil.IsZero() {
		t.Fatal("both cleanups did not enter quarantine")
	}
	time.Sleep(time.Until(lease.QuarantineUntil))
	assertBlocked("elapsed quarantine without explicit release", second)

	lease, err = store.Release(f.ctx, action())
	if err != nil || lease.State != exitrights.LeaseReleased {
		t.Fatal("could not explicitly release the dedicated reservation")
	}
	personalLease, err := store.Reserve(f.ctx, second)
	if err != nil || personalLease.State != exitrights.LeaseReserved || personalLease.PublicIP != second.Candidate.PublicIP ||
		personalLease.UserID != otherOwner || personalLease.CandidateID != second.Candidate.ID {
		t.Fatal("former secondary was not reservable by the other node after release")
	}
	assertDedicatedInheritanceLeaseCount(t, f, second.OperationKey, 1)
}

func dedicatedNATAddress(node uuid.UUID, iface, local, public string) batchRecoveryAddress {
	return batchRecoveryAddress{
		ID: exitrights.StableAddressID(node, iface, local), Interface: iface, LocalIP: local, PublicIP: public,
	}
}
