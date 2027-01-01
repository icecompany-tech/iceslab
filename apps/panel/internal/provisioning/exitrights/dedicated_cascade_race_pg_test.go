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

// Hold the first transaction open until PostgreSQL observes both writers.
// In particular, the lease reader has already acquired its serializable
// snapshot before the competing cascade or GRE intent becomes visible.
func checkDedicatedTransitRace(t *testing.T, observer *pgxpool.Pool, now time.Time, leaseFirst bool, mode string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	node, position := uuid.New(), uuid.New()
	key := "t09-transit-" + node.String()
	_, r := sharedConflictPair(key, ScopeDedicated, now)
	r.Candidate.NodeID = node.String()
	r.Request.ACL.DedicatedNodeIDs = boolSet(node.String())
	memberSQL := "INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)"
	checkSQL := "SELECT FROM cascade_position_nodes WHERE position_id=$3 AND node_id=$4"
	constraint := "dedicated_node_cascade_conflict"
	if mode == "native" {
		// Even an expired, half-withdrawn record still occupies both ends.
		memberSQL = `INSERT INTO panel.native_gre_journal(link_id,revision,plan_sha256,plan,valid_until,status,entry_revoked)
			VALUES($1,1,repeat('a',64),jsonb_build_object('entry',jsonb_build_object('nodeId',$2::uuid),
			       'exit',jsonb_build_object('nodeId',$1::uuid)),now()-interval '1 hour','revoking',true)`
		checkSQL = "SELECT FROM panel.native_gre_journal WHERE link_id=$3 AND plan->'entry'->>'nodeId'=$4::uuid::text"
		constraint = "dedicated_node_native_gre_conflict"
		r.Candidate.PublicIP = "11.43.90.10"
		if leaseFirst {
			r.Candidate.PublicIP = "11.43.90.11"
		}
	} else {
		r.Candidate.PublicIP = "11.43.90.12"
		if leaseFirst {
			r.Candidate.PublicIP = "11.43.90.13"
		}
		cascade := uuid.New()
		if _, err := observer.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())", node, node.String(), node.String()+".test"); err != nil {
			t.Fatal(err)
		}
		seedDedicatedTransitReceipt(t, ctx, observer, node)
		if _, err := observer.Exec(ctx, "INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,$2,$3,now())", cascade, cascade.String(), mode != "enable"); err != nil {
			t.Fatal(err)
		}
		if _, err := observer.Exec(ctx, "INSERT INTO cascade_positions(id,cascade_id,position) VALUES($1,$2,1)", position, cascade); err != nil {
			t.Fatal(err)
		}
		if mode == "enable" {
			if _, err := observer.Exec(ctx, memberSQL, position, node); err != nil {
				t.Fatal(err)
			}
			memberSQL = `UPDATE cascades SET enabled=true WHERE id=(
			  SELECT p.cascade_id FROM cascade_positions p JOIN cascade_position_nodes n ON n.position_id=p.id
			  WHERE p.id=$1 AND n.node_id=$2)`
			checkSQL = `SELECT FROM cascades c JOIN cascade_positions p ON p.cascade_id=c.id
			  JOIN cascade_position_nodes n ON n.position_id=p.id
			  WHERE p.id=$3 AND n.node_id=$4 AND c.enabled`
			r.Candidate.PublicIP = "11.43.90.14"
			if leaseFirst {
				r.Candidate.PublicIP = "11.43.90.15"
			}
		}
	}
	var workers [2]*pgxpool.Pool
	var pid [2]int32
	for i := range workers {
		w, err := pgxpool.NewWithConfig(ctx, observer.Config())
		if err != nil {
			t.Fatal(err)
		}
		workers[i] = w
		defer w.Close()
		if err := w.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid[i]); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := observer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	// The dedicated lease has already run its INSERT hooks by the time
	// it reaches the separate node lock table.
	if leaseFirst {
		_, err = gate.Exec(ctx, "LOCK TABLE panel.exit_lease_node_locks IN SHARE MODE")
	} else {
		_, err = gate.Exec(ctx, memberSQL, position, node)
	}
	if err != nil {
		t.Fatal(err)
	}
	wait := func(holder, waiting int32, done <-chan error) {
		t.Helper()
		for {
			var stopped bool
			if err := gate.QueryRow(ctx, "SELECT COALESCE(NULLIF($1::int,0),pg_backend_pid())=ANY(pg_blocking_pids($2::int))", holder, waiting).Scan(&stopped); err != nil {
				t.Fatal(err)
			}
			if stopped {
				return
			}
			select {
			case early := <-done:
				t.Fatalf("T09 %s writer completed before conflicting commit, lease first %t, succeeded %t", mode, leaseFirst, early == nil)
			case <-ctx.Done():
				t.Fatal("missing T09 lock wait")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	leaseDone, topologyDone := make(chan error, 1), make(chan error, 1)
	go func() { _, e := newLeaseStoreAt(workers[0], now).Reserve(ctx, r); leaseDone <- e }()
	wait(0, pid[0], leaseDone)
	if leaseFirst {
		go func() { _, e := workers[1].Exec(ctx, memberSQL, position, node); topologyDone <- e }()
		wait(pid[0], pid[1], topologyDone)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	leaseErr := <-leaseDone
	if leaseFirst {
		var pg *pgconn.PgError
		if leaseErr != nil || !errors.As(<-topologyDone, &pg) || pg.Code != "23505" || pg.ConstraintName != constraint {
			t.Fatal("expected lease and exact topology conflict")
		}
	} else if !errors.Is(leaseErr, ErrLeaseConflict) {
		t.Fatal("expected dedicated lease conflict after committed topology")
	}
	var sold, locked, transit bool
	if err := observer.QueryRow(ctx, `SELECT
 EXISTS(SELECT FROM panel.exit_leases WHERE operation_key=$1),
 EXISTS(SELECT FROM panel.exit_lease_node_locks WHERE node_id=$2),
 EXISTS(`+checkSQL+`)`, key, node.String(), position, node).Scan(&sold, &locked, &transit); err != nil {
		t.Fatal(err)
	}
	if sold != leaseFirst || locked != leaseFirst || transit == leaseFirst {
		t.Fatal("partial T09 race outcome")
	}
	if mode == "native" && !leaseFirst {
		if _, err := observer.Exec(ctx, `UPDATE panel.native_gre_journal SET status='revoked',exit_revoked=true WHERE link_id=$1`, position); err != nil {
			t.Fatal(err)
		}
		if _, err := newLeaseStoreAt(observer, now).Reserve(ctx, r); err != nil {
			t.Fatal("fully revoked GRE link still blocked the dedicated lease")
		}
	}
}
