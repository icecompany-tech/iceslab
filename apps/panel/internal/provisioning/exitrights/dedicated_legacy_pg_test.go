package exitrights

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Keep the retirement gate satisfied so that a rejection here proves a
// topology conflict. The worker that records the proof has its own PG test.
func seedDedicatedTransitReceipt(t *testing.T, ctx context.Context, pool *pgxpool.Pool, node uuid.UUID) {
	t.Helper()
	tag, err := pool.Exec(ctx, `WITH synced AS (
 UPDATE nodes SET desired_revision=1,applied_revision=1,config_changed_at=now(),last_inbound_sync_at=now()
 WHERE id=$1 AND desired_revision=0 AND applied_revision=0
 RETURNING id,applied_revision,address,last_inbound_sync_at
) , inv AS (
 INSERT INTO panel.node_address_inventory(node_id,target,generation,revision,observed_at,snapshot)
 SELECT id,address,gen_random_uuid(),1,now(),'{}'::jsonb FROM synced RETURNING node_id,generation
) INSERT INTO panel.inbound_retirements(node_id,revision,target,built_at,generation)
 SELECT id,applied_revision,address,last_inbound_sync_at,generation FROM synced JOIN inv ON node_id=id`, node)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("missing transit retirement fixture")
	}
}

// A legacy hop stores material on one end of a link. Neither side can
// be sold while that material still exists, even if the cascade is off.
func checkLegacyDedicatedEnds(t *testing.T, ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	t.Helper()
	for _, tc := range []struct {
		mode, ip string
		issuer   int
	}{{"chain", "11.43.92.1", 0}, {"balancer", "11.43.92.2", 1}} {
		nodes := [2]uuid.UUID{uuid.New(), uuid.New()}
		id := uuid.New()
		if _, err := pool.Exec(ctx, "INSERT INTO cascades(id,name,enabled,mode,updated_at) VALUES($1,$2,false,$3,now())", id, id.String(), tc.mode); err != nil {
			t.Fatal(err)
		}
		for i, n := range nodes {
			if _, err := pool.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())", n, n.String(), n.String()+".test"); err != nil {
				t.Fatal(err)
			}
			seedDedicatedTransitReceipt(t, ctx, pool, n)
			if _, err := pool.Exec(ctx, `INSERT INTO cascade_hops(id,cascade_id,node_id,position) VALUES($1,$2,$3,$4)`, uuid.New(), id, n, i); err != nil {
				t.Fatal(err)
			}
		}
		const material = `UPDATE cascade_hops SET link_config='{"protocol":"vless","port":24000}' WHERE cascade_id=$1 AND node_id=$2`
		if _, err := pool.Exec(ctx, material, id, nodes[tc.issuer]); err != nil {
			t.Fatal(err)
		}
		req := dedicatedCascadeLease("t09-legacy-"+tc.mode, nodes[1-tc.issuer], uuid.New(), tc.ip, now)
		store := newLeaseStoreAt(pool, now)
		if _, err := store.Reserve(ctx, req); !errors.Is(err, ErrLeaseConflict) {
			t.Fatalf("legacy %s receiver was not protected", tc.mode)
		}
		if _, err := pool.Exec(ctx, "UPDATE cascade_hops SET link_config=NULL WHERE cascade_id=$1", id); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Reserve(ctx, req); err != nil {
			t.Fatal("dedicated sale after clearing material failed")
		}
		_, err := pool.Exec(ctx, material, id, nodes[tc.issuer])
		assertDedicatedCascadeConstraint(t, err, "restoring legacy material")
	}
}
