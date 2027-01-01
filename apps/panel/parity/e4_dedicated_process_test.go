package parity_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/jackc/pgx/v5/pgconn"
)

// Each agent has a valid retirement receipt in its own right. A second
// agent cannot take over the previous lease's application receipts.
func checkDedicatedProcessChange(t *testing.T, f productAccessOperator) {
	t.Helper()
	for i, step := range []string{"activate", "resume", "second-side", "renew", "first-side", "expired-active", "expired-paused"} {
		node := uuid.New()
		req := dedicatedInheritanceRequest(node, uuid.New(), time.Now().UTC())
		req.OperationKey = uuid.NewString()
		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,$2,$3,'online',decode('00','hex'),now())`, node, "generation-"+step, fmt.Sprintf("127.0.0.1:%d", 41261+i))
		f.cleanup(func() {
			f.exec("DELETE FROM panel.exit_leases WHERE operation_key=$1", req.OperationKey)
			f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", node)
			f.exec("DELETE FROM nodes WHERE id=$1", node)
		})
		addresses := []batchRecoveryAddress{dedicatedNATAddress(node, "eth0", "10.88.0.15", fmt.Sprintf("208.67.219.%d", i+40))}
		saveBatchRecoveryInventory(t, f, node, addresses)
		seedDedicatedRetirement(t, f, node)
		s := exitrights.NewStore(f.pool)
		l, err := s.ReserveDedicated(f.ctx, req)
		if err != nil {
			t.Fatal("cannot prepare generation reservation", step)
		}
		action := func() exitrights.LeaseAction {
			return exitrights.LeaseAction{LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version}
		}
		apply := func(side exitrights.LeaseSide) (exitrights.Lease, error) {
			return s.Apply(f.ctx, exitrights.ApplyReceipt{LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version, Side: side, PublicIP: l.PublicIP}, time.Now().UTC())
		}
		if step != "first-side" {
			l, err = apply(exitrights.LeaseSideEntry)
			if err != nil {
				t.Fatal("entry apply", step)
			}
		}
		if step != "second-side" && step != "first-side" {
			l, err = apply(exitrights.LeaseSideExit)
			if err != nil {
				t.Fatal("exit apply", step)
			}
			l, err = s.ConfirmExternalIP(f.ctx, exitrights.ExternalIPProof{LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version, PublicIP: l.PublicIP})
			if err != nil {
				t.Fatal("confirm synthetic external IP", step)
			}
		}
		expiry := step == "expired-active" || step == "expired-paused"
		if step == "resume" || step == "renew" || expiry {
			l, err = s.Activate(f.ctx, action(), time.Now().UTC())
			if err != nil || l.State != exitrights.LeaseActive {
				t.Fatal("activate on original generation", step)
			}
			if step == "resume" || step == "expired-paused" {
				l, err = s.Pause(f.ctx, action())
				if err != nil || l.State != exitrights.LeasePaused {
					t.Fatal("pause on original generation")
				}
			}
		}

		if expiry {
			checkDedicatedRenewalDeadline(t, f, l)
			continue
		}
		saveBatchRecoveryInventory(t, f, node, addresses)
		var replaced bool
		err = f.pool.QueryRow(f.ctx, `UPDATE panel.inbound_retirements r SET generation=i.generation
 FROM panel.node_address_inventory i WHERE r.node_id=$1 AND i.node_id=r.node_id
 AND i.generation<>r.generation RETURNING true`, node).Scan(&replaced)
		if err != nil || !replaced {
			t.Fatal("replacement agent did not establish independent evidence", step)
		}
		s = exitrights.NewStore(f.pool)
		switch step {
		case "activate":
			_, err = s.Activate(f.ctx, action(), time.Now().UTC())
		case "resume":
			_, err = s.Resume(f.ctx, action(), time.Now().UTC())
		case "renew":
			_, err = s.Renew(f.ctx, action(), time.Minute, time.Now().UTC())
		case "second-side":
			_, err = apply(exitrights.LeaseSideExit)
		case "first-side":
			_, err = apply(exitrights.LeaseSideEntry)
		}
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23505" || pg.ConstraintName != "dedicated_node_retirement_required" {
			t.Errorf("dedicated %s crossed agent generation, accepted=%t", step, err == nil)
			continue
		}
		var intact bool
		if err = f.pool.QueryRow(f.ctx, `SELECT l.state=$2 AND l.version=$3 AND
 (SELECT count(*) FROM panel.exit_lease_receipts WHERE lease_id=l.id)=$4
 FROM panel.exit_leases l WHERE operation_key=$1`, l.OperationKey, string(l.State), int64(l.Version), len(l.Applied)).Scan(&intact); err != nil || !intact {
			t.Fatal("rejected generation change modified lease", step)
		}
		out, err := s.Revoke(f.ctx, action())
		if err != nil || out.State != exitrights.LeaseWithdrawing {
			t.Fatal("generation change blocked withdrawal", step)
		}
	}
}

// Both active and paused leases may be renewed. A request started in
// time cannot resurrect one that expired while the writer was blocked.
func checkDedicatedRenewalDeadline(t *testing.T, f productAccessOperator, l exitrights.Lease) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	s := exitrights.NewStore(f.pool)
	a := exitrights.LeaseAction{LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version}
	live, err := s.Renew(ctx, a, 1500*time.Millisecond, time.Now().UTC())
	if err != nil || live.Version != a.Version+1 || live.State != l.State {
		t.Fatal("fresh dedicated renewal failed", l.State)
	}
	a.Version = live.Version
	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin renewal holder")
	}
	defer func() { _ = holder.Rollback(f.ctx) }()
	var before time.Time
	if err := holder.QueryRow(ctx, `SELECT clock_timestamp() FROM panel.exit_leases WHERE operation_key=$1 AND state=$2 FOR UPDATE`, l.OperationKey, string(l.State)).Scan(&before); err != nil || !before.Before(live.ExpiresAt) {
		t.Fatal("no live lease to renew after lock")
	}
	done := make(chan error, 1)
	go func() {
		_, renewErr := s.Renew(ctx, a, time.Minute, before)
		done <- renewErr
	}()
	blocked := waitForHostSelectionBlock(ctx, f, int(holder.Conn().PgConn().PID()))
	expired := blocked && waitDedicatedActivationPGClock(ctx, f, live.ExpiresAt)
	releaseErr := holder.Rollback(f.ctx)
	if !expired || releaseErr != nil {
		cancel()
	}
	err = <-done
	if !expired || releaseErr != nil {
		t.Fatal("could not hold renewal across expiry")
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23505" || pg.ConstraintName != "dedicated_node_retirement_required" {
		t.Errorf("dedicated renewal crossed old deadline state=%s accepted=%t", l.State, err == nil)
		return
	}
	var intact bool
	if err = f.pool.QueryRow(ctx, `SELECT version=$2 AND state=$3 AND expires_at=$4 FROM panel.exit_leases WHERE operation_key=$1`, l.OperationKey, int64(live.Version), string(l.State), live.ExpiresAt).Scan(&intact); err != nil || !intact {
		t.Fatal("rejected renewal changed expired lease")
	}
	out, err := s.Expire(ctx, a, live.ExpiresAt.Add(time.Millisecond))
	if err != nil || out.State != exitrights.LeaseWithdrawing {
		t.Fatal("expired lease could not be withdrawn")
	}
}
