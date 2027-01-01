package nativegre

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func checkDedicatedNodeAdmission(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	store := NewPostgresStore(pool)
	constraint := func(err error) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "dedicated_node_native_gre_conflict"
	}
	for _, tc := range []struct {
		seed byte
		side Side
		ip   string
	}{
		{71, Entry, "203.0.113.71"},
		{72, Exit, "203.0.113.72"},
	} {
		f := dedicatedNodeGREFixture(t, pool, store, tc.seed)
		leaseID := uuid.New()
		t.Cleanup(func() { cleanDedicatedGRELease(t, pool, leaseID) })
		node := postgresRecord(t, f.plan).fence(tc.side).NodeID
		if err := insertDedicatedGRELease(ctx, pool, leaseID, node, tc.ip); err != nil {
			t.Fatalf("reserve %s node before GRE: %v", tc.side, err)
		}
		result, err := f.c.Apply(ctx, f.plan)
		if !errors.Is(err, wire.ErrNativeGREConflict) || result != (Result{}) {
			t.Fatalf("GRE apply with reserved %s node: expected conflict, got %v", tc.side, err)
		}
		assertCalls(t, f)
		var recorded bool
		err = pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM panel.native_gre_journal WHERE link_id=$1)`, f.plan.LinkID).Scan(&recorded)
		if err != nil || recorded {
			t.Fatalf("refused %s allocation left a journal row: recorded=%t err=%v", tc.side, recorded, err)
		}
	}

	f := dedicatedNodeGREFixture(t, pool, store, 73)
	record := postgresRecord(t, f.plan)
	entryLease, exitLease := uuid.New(), uuid.New()
	t.Cleanup(func() {
		cleanDedicatedGRELease(t, pool, entryLease)
		cleanDedicatedGRELease(t, pool, exitLease)
	})
	leases := []struct {
		side Side
		id   uuid.UUID
		ip   string
	}{
		{Entry, entryLease, "203.0.113.73"},
		{Exit, exitLease, "203.0.113.74"},
	}
	assertPhase := func(phase Status, entryRevoked, exitRevoked bool) {
		t.Helper()
		var status string
		var entry, exit bool
		err := pool.QueryRow(ctx, `SELECT status,entry_revoked,exit_revoked FROM panel.native_gre_journal
			WHERE link_id=$1 AND revision=1`, f.plan.LinkID).Scan(&status, &entry, &exit)
		if err != nil || status != string(phase) || entry != entryRevoked || exit != exitRevoked {
			t.Fatalf("journal phase=%s entry revoked=%t exit revoked=%t err=%v", status, entry, exit, err)
		}
		for _, lease := range leases {
			var count int64
			want := int64(1)
			if phase == Revoked {
				want = 0
			}
			if err := pool.QueryRow(ctx, "SELECT panel.dedicated_native_count($1)", record.fence(lease.side).NodeID).Scan(&count); err != nil || count != want {
				t.Fatalf("preview for %s in %s: matches=%d err=%v", lease.side, phase, count, err)
			}
		}
	}
	assertReservationsBlocked := func(phase Status) {
		t.Helper()
		for _, lease := range leases {
			err := insertDedicatedGRELease(ctx, pool, lease.id, record.fence(lease.side).NodeID, lease.ip)
			if !constraint(err) {
				t.Fatalf("lease for %s during %s: want 23505 dedicated_node_native_gre_conflict, got %v", lease.side, phase, err)
			}
			var exists bool
			err = pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM panel.exit_leases WHERE id=$1)`, lease.id).Scan(&exists)
			if err != nil || exists {
				t.Fatalf("refused %s lease left a reservation: exists=%t err=%v", lease.side, exists, err)
			}
		}
	}
	result, err := f.c.Apply(ctx, f.plan)
	if err != nil || result != record.result() {
		t.Fatalf("activate GRE before lease attempts: %v", err)
	}
	assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry")
	assertPhase(Active, false, false)
	assertReservationsBlocked(Active)

	lost := errors.New("synthetic lost exit revoke receipt")
	f.transport.calls = nil
	f.transport.hook = func(call string) error {
		if call == "revoke exit" {
			return lost
		}
		return nil
	}
	if err := f.c.Revoke(ctx, f.plan.LinkID, f.plan.Revision); !errors.Is(err, lost) {
		t.Fatalf("revoke with missing exit receipt: %v", err)
	}
	assertCalls(t, f, "revoke entry", "revoke exit")
	assertPhase(Revoking, true, false)
	assertReservationsBlocked(Revoking)

	f.transport.calls, f.transport.hook = nil, nil
	if err := f.c.Revoke(ctx, f.plan.LinkID, f.plan.Revision); err != nil {
		t.Fatalf("confirm remaining GRE revoke: %v", err)
	}
	assertCalls(t, f, "revoke exit")
	assertPhase(Revoked, true, true)
	for _, lease := range leases {
		node := record.fence(lease.side).NodeID
		if err := insertDedicatedGRELease(ctx, pool, lease.id, node, lease.ip); err != nil {
			t.Fatalf("reserve %s node after both revokes: %v", lease.side, err)
		}
		var stored bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM panel.exit_leases
			WHERE id=$1 AND node_id=$2 AND state='reserved' AND resource_scope='dedicated_node')`, lease.id, node.String()).Scan(&stored)
		if err != nil || !stored {
			t.Fatalf("%s reservation missing after revoke: %v", lease.side, err)
		}
	}
}

func dedicatedNodeGREFixture(t *testing.T, pool *pgxpool.Pool, store *PostgresStore, seed byte) *fixture {
	t.Helper()
	f := postgresFixture(t, store, seed)
	f.now = time.Now().UTC().Truncate(time.Microsecond)
	f.plan.IssuedAt, f.plan.ValidUntil = f.now, f.now.Add(wire.NativeGRELifetime)
	f.plan.PairID, f.plan.AttemptID = uuid.New(), uuid.New()
	f.plan.Entry.NodeID, f.plan.Exit.NodeID = uuid.New(), uuid.New()
	f.admission.Pair.ID, f.admission.Pair.Entry, f.admission.Pair.Exit = f.plan.PairID, f.plan.Entry.NativeGREPairSide, f.plan.Exit.NativeGREPairSide
	f.admission.Entry.NodeID, f.admission.Exit.NodeID = f.plan.Entry.NodeID, f.plan.Exit.NodeID
	f.admission.Resources[0].NodeID, f.admission.Resources[1].NodeID = f.plan.Entry.NodeID, f.plan.Exit.NodeID

	// The provisioning schema stores the endpoints as UUIDs without a
	// foreign key to the public node catalog.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, `DELETE FROM panel.native_gre_journal WHERE link_id=$1`, f.plan.LinkID); err != nil {
			t.Errorf("clean synthetic GRE journal: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM panel.native_gre_pairs WHERE pair_id=$1`, f.plan.PairID); err != nil {
			t.Errorf("clean synthetic GRE pair: %v", err)
		}
	})
	if _, err := pool.Exec(t.Context(), `INSERT INTO panel.native_gre_pairs
		(pair_id,version,approved,entry_node_id,exit_node_id,entry_outer,exit_outer)
		VALUES($1,1,true,$2,$3,$4,$5)`, f.plan.PairID, f.plan.Entry.NodeID, f.plan.Exit.NodeID,
		f.plan.Entry.Outer.String(), f.plan.Exit.Outer.String()); err != nil {
		t.Fatalf("insert synthetic approved GRE pair: %v", err)
	}
	return f
}

func insertDedicatedGRELease(ctx context.Context, pool *pgxpool.Pool, leaseID, node uuid.UUID, ip string) error {
	_, err := pool.Exec(ctx, `INSERT INTO panel.exit_leases
		(id,operation_key,version,state,user_id,pool_id,product,protocol,candidate_id,node_id,public_ip,
		expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,
		candidate_weight,candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
		VALUES($1,'dedicated-gre-' || $1::uuid::text,1,'reserved',$2,'fixture','fixture','xray',$1::uuid::text,$3,$4::text::inet,
		now()+interval '1 hour',3600000000000,60000000000,'fixture','dedicated_node',$2,1,1,true,true,'confirmed')`,
		leaseID, leaseID.String(), node.String(), ip)
	return err
}

func cleanDedicatedGRELease(t *testing.T, pool *pgxpool.Pool, leaseID uuid.UUID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `DELETE FROM panel.exit_leases WHERE id=$1`, leaseID); err != nil {
		t.Errorf("clean synthetic dedicated node lease: %v", err)
	}
}
