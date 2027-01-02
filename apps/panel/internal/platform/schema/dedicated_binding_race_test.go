package schema

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func checkDedicatedBindingRace(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()

	for _, leaseFirst := range []bool{true, false} {
		caseCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		node, profile, binding := uuid.New(), uuid.New(), uuid.New()
		leaseID := uuid.New()
		publicIP := "198.51.100.231"
		if !leaseFirst {
			publicIP = "198.51.100.232"
		}

		var leaseTx, bindingTx *sql.Tx
		var loserDone <-chan struct{}
		cleanup := func() {
			cancel()
			if loserDone != nil {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
				select {
				case <-loserDone:
				case <-cleanupCtx.Done():
				}
				cleanupCancel()
			}
			if leaseTx != nil {
				_ = leaseTx.Rollback()
			}
			if bindingTx != nil {
				_ = bindingTx.Rollback()
			}
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cleanupCancel()
			if _, err := db.ExecContext(cleanupCtx, "DELETE FROM public.profile_node_bindings WHERE id=$1", binding); err != nil {
				t.Errorf("cleanup dedicated binding race binding: %v", err)
			}
			if _, err := db.ExecContext(cleanupCtx, "DELETE FROM panel.exit_leases WHERE id=$1", leaseID); err != nil {
				t.Errorf("cleanup dedicated binding race lease: %v", err)
			}
			if _, err := db.ExecContext(cleanupCtx, "DELETE FROM profiles WHERE id=$1", profile); err != nil {
				t.Errorf("cleanup dedicated binding race profile: %v", err)
			}
			if _, err := db.ExecContext(cleanupCtx, "DELETE FROM nodes WHERE id=$1", node); err != nil {
				t.Errorf("cleanup dedicated binding race node: %v", err)
			}
		}
		if _, err := db.ExecContext(caseCtx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
VALUES($1,$2,$2,'fixture',now())`, node, node.String()+".test"); err != nil {
			t.Fatal("create dedicated binding race node", err)
		}
		if _, err := db.ExecContext(caseCtx, `INSERT INTO profiles(id,name,protocol,config)
VALUES($1,$2,'xray','{}')`, profile, "dedicated-binding-race-"+profile.String()); err != nil {
			t.Fatal("create dedicated binding race profile", err)
		}
		cleanupCase := true
		defer func() {
			if cleanupCase {
				cleanup()
			}
		}()

		leaseTx, err := db.BeginTx(caseCtx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			t.Fatal("begin serializable dedicated lease transaction", err)
		}
		bindingTx, err = db.BeginTx(caseCtx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			_ = leaseTx.Rollback()
			t.Fatal("begin read committed binding transaction", err)
		}

		leasePID := dedicatedBindingRacePID(t, caseCtx, leaseTx)
		bindingPID := dedicatedBindingRacePID(t, caseCtx, bindingTx)
		bindingInsert := func() error {
			_, err := bindingTx.ExecContext(caseCtx, `INSERT INTO profile_node_bindings
(id,node_id,profile_id,port,transport,enabled) VALUES($1,$2,$3,35871,'tcp',true)`, binding, node, profile)
			return err
		}
		leaseInsert := func() error {
			_, err := leaseTx.ExecContext(caseCtx, `INSERT INTO panel.exit_leases
(id,operation_key,version,state,user_id,squad_id,pool_id,product,protocol,candidate_id,node_id,public_ip,
 expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,
 candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
VALUES($1,$2,1,'reserved',$3,'','race-pool','race-product','xray','race-candidate',$4,$5,
 now()+interval '1 hour',60000000000,60000000000,$2,'dedicated_node',$3,1,1,true,true,'confirmed')`,
				leaseID, "dedicated-binding-race-"+leaseID.String(), "race-user-"+leaseID.String(), node.String(), publicIP)
			return err
		}

		var blockedPID int
		var winnerTx, loserTx *sql.Tx
		var loserPID int
		var loserInsert func() error
		if leaseFirst {
			if err := leaseInsert(); err != nil {
				_ = leaseTx.Rollback()
				_ = bindingTx.Rollback()
				t.Fatal("insert winning dedicated lease", err)
			}
			winnerTx, loserTx, blockedPID, loserPID, loserInsert = leaseTx, bindingTx, leasePID, bindingPID, bindingInsert
		} else {
			if err := bindingInsert(); err != nil {
				_ = leaseTx.Rollback()
				_ = bindingTx.Rollback()
				t.Fatal("insert winning ordinary binding", err)
			}
			winnerTx, loserTx, blockedPID, loserPID, loserInsert = bindingTx, leaseTx, bindingPID, leasePID, leaseInsert
		}

		loserResult := make(chan error, 1)
		loserDoneChannel := make(chan struct{})
		loserDone = loserDoneChannel
		go func() {
			defer close(loserDoneChannel)
			loserResult <- loserInsert()
		}()
		dedicatedBindingRaceWaitBlocked(t, caseCtx, db, loserPID, blockedPID)
		if err := winnerTx.Commit(); err != nil {
			_ = loserTx.Rollback()
			t.Fatal("commit winning dedicated binding race transaction", err)
		}
		loserErr := <-loserResult
		_ = loserTx.Rollback()
		dedicatedBindingRaceAssertLoser(t, caseCtx, db, loserErr, leaseFirst, leaseID, node, publicIP)

		var leaseCount, bindingCount int
		if err := db.QueryRowContext(caseCtx, `SELECT
 (SELECT count(*) FROM panel.exit_leases WHERE id=$1 AND state<>'released'),
 (SELECT count(*) FROM public.profile_node_bindings WHERE id=$2 AND enabled)`, leaseID, binding).Scan(&leaseCount, &bindingCount); err != nil {
			t.Fatal("count dedicated binding race winner", err)
		}
		if leaseFirst && (leaseCount != 1 || bindingCount != 0) || !leaseFirst && (leaseCount != 0 || bindingCount != 1) {
			t.Fatalf("dedicated binding race winner counts lease=%d binding=%d", leaseCount, bindingCount)
		}
		cleanup()
		cleanupCase = false
	}
}

func dedicatedBindingRacePID(t *testing.T, ctx context.Context, tx *sql.Tx) int {
	t.Helper()
	var pid int
	if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal("read dedicated binding race backend pid", err)
	}
	return pid
}

func dedicatedBindingRaceWaitBlocked(t *testing.T, ctx context.Context, db *sql.DB, blockedPID, blockerPID int) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		err := db.QueryRowContext(waitCtx, `SELECT $2 = ANY(pg_blocking_pids($1))`, blockedPID, blockerPID).Scan(&blocked)
		if err == nil && blocked {
			return
		}
		select {
		case <-waitCtx.Done():
			t.Fatal("dedicated binding race did not observe pg_blocking_pids")
		case <-ticker.C:
		}
	}
}

func dedicatedBindingRaceAssertLoser(t *testing.T, ctx context.Context, db *sql.DB, err error, leaseFirst bool, leaseID, node uuid.UUID, publicIP string) {
	t.Helper()
	if err == nil {
		t.Fatal("dedicated binding race accepted both transactions")
	}
	if dedicatedBindingRaceSQLState(err) == "40001" {
		if leaseFirst {
			t.Fatal("ordinary binding unexpectedly used a stale serializable snapshot")
		}
		retry, retryErr := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if retryErr != nil {
			t.Fatal("begin dedicated binding race retry", retryErr)
		}
		_, retryErr = retry.ExecContext(ctx, `INSERT INTO panel.exit_leases
(id,operation_key,version,state,user_id,squad_id,pool_id,product,protocol,candidate_id,node_id,public_ip,
 expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,
 candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
VALUES($1,$2,1,'reserved',$3,'','race-pool','race-product','xray','race-candidate',$4,$5,
 now()+interval '1 hour',60000000000,60000000000,$2,'dedicated_node',$3,1,1,true,true,'confirmed')`,
			leaseID, "dedicated-binding-race-retry-"+leaseID.String(), "race-user-"+leaseID.String(), node.String(), publicIP)
		_ = retry.Rollback()
		if !dedicatedBindingRaceConflict(retryErr) {
			t.Fatalf("dedicated binding race retry returned %s, want 23505 dedicated_node_binding_conflict", dedicatedBindingRaceSQLState(retryErr))
		}
		return
	}
	if !dedicatedBindingRaceConflict(err) {
		t.Fatalf("dedicated binding race loser returned %s, want 23505 dedicated_node_binding_conflict", dedicatedBindingRaceSQLState(err))
	}
}

func dedicatedBindingRaceConflict(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "dedicated_node_binding_conflict"
}

func dedicatedBindingRaceSQLState(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}
