package app

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/jackc/pgx/v5/pgxpool"
)

func checkDedicatedExpiryCases(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()

	expiredAt := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	futureAt := expiredAt.Add(2 * time.Hour)
	type expiryCase struct {
		name, state, scope, publicIP string
		expiresAt                    time.Time
		shouldExpire                 bool
	}
	cases := []expiryCase{
		{name: "reserved", state: string(exitrights.LeaseReserved), scope: string(exitrights.ScopeDedicated), publicIP: "198.18.0.1", expiresAt: expiredAt, shouldExpire: true},
		{name: "applying", state: string(exitrights.LeaseApplying), scope: string(exitrights.ScopeDedicated), publicIP: "198.18.0.2", expiresAt: expiredAt, shouldExpire: true},
		{name: "active", state: string(exitrights.LeaseActive), scope: string(exitrights.ScopeDedicated), publicIP: "198.18.0.3", expiresAt: expiredAt, shouldExpire: true},
		{name: "paused", state: string(exitrights.LeasePaused), scope: string(exitrights.ScopeDedicated), publicIP: "198.18.0.4", expiresAt: expiredAt, shouldExpire: true},
		{name: "future", state: string(exitrights.LeaseReserved), scope: string(exitrights.ScopeDedicated), publicIP: "198.18.0.5", expiresAt: futureAt},
		{name: "personal", state: string(exitrights.LeaseActive), scope: string(exitrights.ScopePersonal), publicIP: "198.18.0.6", expiresAt: expiredAt},
		{name: "withdrawing", state: string(exitrights.LeaseWithdrawing), scope: string(exitrights.ScopeDedicated), publicIP: "198.18.0.7", expiresAt: expiredAt},
		{name: "quarantine", state: string(exitrights.LeaseQuarantine), scope: string(exitrights.ScopeDedicated), publicIP: "198.18.0.8", expiresAt: expiredAt},
		{name: "released", state: string(exitrights.LeaseReleased), scope: string(exitrights.ScopeDedicated), publicIP: "198.18.0.9", expiresAt: expiredAt},
	}
	ids := make([]uuid.UUID, 0, len(cases))
	defer func() {
		if _, err := pool.Exec(ctx, "DELETE FROM panel.exit_leases WHERE id=ANY($1::uuid[])", ids); err != nil {
			t.Error("cleanup dedicated expiry fixtures")
		}
	}()

	for _, tc := range cases {
		leaseID := uuid.New()
		ids = append(ids, leaseID)
		nodeID := "t09m-opaque-" + leaseID.String()
		operationKey := "t09m-expiry-" + tc.name + "-" + leaseID.String()
		userID := "t09m-user-" + leaseID.String()
		poolID := "t09m-pool-" + leaseID.String()
		productID := "t09m-product-" + leaseID.String()
		candidateID := "t09m-candidate-" + leaseID.String()

		if _, err := pool.Exec(ctx, `INSERT INTO panel.exit_leases
 (id,operation_key,version,state,user_id,squad_id,pool_id,product,protocol,candidate_id,node_id,public_ip,
  expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,group_id,
  candidate_weight,candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
 VALUES($1,$2,1,$11,$3,'',$4,$5,'xray',$6,$7,$8,$9,3600000000000,60000000000,
        't09m-request',$10,$3,'',1,1,true,true,'confirmed')`,
			leaseID, operationKey, userID, poolID, productID, candidateID, nodeID, tc.publicIP, tc.expiresAt, tc.scope, tc.state); err != nil {
			t.Fatal("insert dedicated expiry lease")
		}
		if tc.state == string(exitrights.LeaseReleased) {
			continue
		}
		if _, err := pool.Exec(ctx, `INSERT INTO panel.exit_lease_node_locks(node_id,lease_id,dedicated) VALUES($1,$2,$3)`, nodeID, leaseID, tc.scope == string(exitrights.ScopeDedicated)); err != nil {
			t.Fatal("insert dedicated expiry node lock")
		}
	}

	if got, err := exitrights.NewStore(pool).ExpireDueDedicated(ctx); err != nil || got != 4 {
		t.Fatalf("ExpireDueDedicated changed %d rows", got)
	}
	check := func() {
		t.Helper()
		for i, tc := range cases {
			var state, publicIP, nodeID string
			var version int64
			var expiresAt time.Time
			id := ids[i]
			if err := pool.QueryRow(ctx, `SELECT state,version,host(public_ip),node_id,expires_at
FROM panel.exit_leases WHERE id=$1`, id).Scan(&state, &version, &publicIP, &nodeID, &expiresAt); err != nil {
				t.Fatal("read dedicated expiry lease")
			}
			wantState, wantVersion := tc.state, int64(1)
			if tc.shouldExpire {
				wantState, wantVersion = string(exitrights.LeaseWithdrawing), 2
			}
			if state != wantState || version != wantVersion || publicIP != tc.publicIP || nodeID != "t09m-opaque-"+id.String() || !expiresAt.Equal(tc.expiresAt) {
				t.Fatal("dedicated expiry changed an unrelated lease field")
			}
		}
		var locks, claims, cleanups int
		if err := pool.QueryRow(ctx, `SELECT
    (SELECT count(*) FROM panel.exit_lease_node_locks WHERE lease_id=ANY($1::uuid[])),
    (SELECT count(*) FROM panel.exit_lease_address_claims WHERE lease_id=ANY($1::uuid[])),
    (SELECT count(*) FROM panel.exit_lease_cleanups WHERE lease_id=ANY($1::uuid[]))`, ids).Scan(&locks, &claims, &cleanups); err != nil || locks != len(cases)-1 || claims != len(cases)-2 || cleanups != 0 {
			t.Fatal("dedicated expiry changed node locks, address claims or cleanup receipts")
		}
	}
	check()
	if got, err := exitrights.NewStore(pool).ExpireDueDedicated(ctx); err != nil || got != 0 {
		t.Fatalf("repeated ExpireDueDedicated changed %d rows", got)
	}
	check()
}

// Exercise both sides of the batch boundary. Ordering is by deadline,
// with the ID breaking ties even when the oldest leases all expire at once.
func checkDedicatedExpiryBatch(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(ctx, `INSERT INTO panel.exit_leases(
 id,operation_key,version,state,user_id,pool_id,product,protocol,candidate_id,node_id,public_ip,
 expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,
 candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
 SELECT gen_random_uuid(),'batch-'||i,1,'reserved','test-owner','batch','product','xray','address-'||i,'batch-node-'||i,
 '198.18.2.0'::inet+i,statement_timestamp() - interval '1 hour',1000000000,1000000000,'batch','dedicated_node','test-owner',
 1,1,true,true,'confirmed' FROM generate_series(1,129) AS i`)
	if err != nil {
		t.Fatal("expiry batch fixture failed")
	}
	store := exitrights.NewStore(pool)
	for _, want := range []int64{128, 1, 0} {
		n, err := store.ExpireDueDedicated(ctx)
		if err != nil || n != want {
			t.Fatalf("dedicated expiry batch size %d, want %d", n, want)
		}
		if want == 128 {
			var last bool
			if err = pool.QueryRow(ctx, `SELECT state='reserved' AND version=1 FROM panel.exit_leases
 WHERE pool_id='batch' ORDER BY id DESC LIMIT 1`).Scan(&last); err != nil || !last {
				t.Fatal("expiry batch tie break changed")
			}
		}
	}
	if tag, err := pool.Exec(ctx, `DELETE FROM panel.exit_leases WHERE pool_id='batch' AND state='withdrawing' AND version=2`); err != nil || tag.RowsAffected() != 129 {
		t.Fatal("expiry batch did not withdraw exactly once")
	}
}
