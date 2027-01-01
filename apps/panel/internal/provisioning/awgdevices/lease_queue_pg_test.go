package awgdevices_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

var errQueueACK = errors.New("synthetic invalid AWG lease ACK")

type timedQueueAgent struct {
	badACK         bool
	ownerA, ownerB uuid.UUID
	enteredA       chan struct{}
	renewB         chan wire.AWGDeviceLease
	releaseA       chan struct{}
	legacy         atomic.Int32
}

func (a *timedQueueAgent) ReconcileAWGDevices(context.Context, uuid.UUID, wire.AWGDeviceSnapshot) error {
	a.legacy.Add(1)
	return errors.New("unexpected v2 AWG delivery")
}

func (a *timedQueueAgent) ReconcileAWGDeviceLease(ctx context.Context, _ uuid.UUID, cmd wire.AWGDeviceLease) error {
	switch {
	case a.badACK && cmd.Snapshot.UserID == a.ownerA.String() && cmd.PreviousExpiresAt > 0 && len(cmd.Snapshot.Devices) > 0:
		return errQueueACK
	case cmd.Snapshot.UserID == a.ownerA.String() && len(cmd.Snapshot.Devices) == 0:
		close(a.enteredA)
		select {
		case <-a.releaseA:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	case cmd.Snapshot.UserID == a.ownerB.String() && len(cmd.Snapshot.Devices) > 0:
		// Force overlap in either execution order, including the case
		// where a scheduler simply prioritizes B but serializes all I/O.
		select {
		case <-a.enteredA:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case a.renewB <- cmd:
			return nil
		default:
			return errors.New("repeated renewal")
		}
	}
	return errors.New("unexpected owner or device roster")
}

func checkTimedQueue(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fx awgReconcileFixture, target awgdevices.Target) {
	t.Helper()
	checkWithdrawalDuringRenewal(t, ctx, pool, fx, target, "retry", 71)
	checkWithdrawalDuringRenewal(t, ctx, pool, fx, target, "first", 73)
	checkWithdrawalDuringRenewal(t, ctx, pool, fx, target, "bad ACK", 75)
}

func checkWithdrawalDuringRenewal(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fx awgReconcileFixture, target awgdevices.Target, scenario string, start byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	store := awgdevices.NewStore(pool)
	// Give A a strictly earlier cutoff than B. Even with both owners in
	// the live queue the failed ACK must be processed before B's renewal.
	// Extend both accounts only after the node has accepted the short
	// leases, so eligibility does not depend on sleeping across a second.
	execAWGFixture(t, ctx, pool, `UPDATE users SET expire_at=statement_timestamp()+
		CASE WHEN id=$1 THEN interval '40 seconds' ELSE interval '80 seconds' END
		WHERE id IN ($1,$2)`, fx.userA, fx.userB)
	setup := &timedAWGAgent{failWithdrawals: true}
	first := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, start, fmt.Sprintf("10.66.66.%d", start))
	if _, err := store.ConfirmDevice(ctx, setup, target, first.Identity); err != nil {
		t.Fatal("grant A", err)
	}
	if scenario != "bad ACK" {
		if _, err := store.Revoke(ctx, first.Identity, first.Revision); err != nil {
			t.Fatal("revoke A", err)
		}
	}
	if scenario == "retry" {
		forceAWGDue(t, ctx, pool, fx.binding)
		if store.ReconcileDue(ctx, setup) == nil {
			t.Fatal("expected failed withdrawal")
		}
		assertTimedAWGPhaseAndDeadlines(t, ctx, pool, fx.binding, fx.userA, "withdrawing")
	} else {
		// A new denial or a failed ACK is discovered in the live queue.
		assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "active")
	}
	second := reserveReconcileDevice(t, ctx, store, fx.userB, fx.profile, start+1, fmt.Sprintf("10.66.66.%d", start+1))
	if _, err := store.ConfirmDevice(ctx, setup, target, second.Identity); err != nil {
		t.Fatal("grant B", err)
	}
	want := 2
	if scenario == "retry" {
		want++
	}
	if setup.legacy != 0 || len(setup.calls) != want {
		t.Fatal("unexpected setup transport")
	}
	oldB := setup.calls[want-1]
	var oldAttempt int64
	if err := pool.QueryRow(ctx, "SELECT lease_attempt FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2", fx.binding, fx.userB).Scan(&oldAttempt); err != nil {
		t.Fatal(err)
	}
	if setup.calls[0].ExpiresAt >= oldB.ExpiresAt || oldB.ExpiresAt >= time.Now().Unix()+120 {
		t.Fatal("queue fixture did not establish two ordered short leases")
	}
	execAWGFixture(t, ctx, pool, "UPDATE users SET expire_at=NULL WHERE id IN ($1,$2)", fx.userA, fx.userB)
	execAWGFixture(t, ctx, pool, `UPDATE panel.awg_deliveries SET next_check_at='epoch'::timestamptz+
	    CASE WHEN owner_id=$2 THEN interval '0 seconds' ELSE interval '1 second' END
	    WHERE binding_id=$1`, fx.binding, fx.userA)
	agent := &timedQueueAgent{
		badACK: scenario == "bad ACK", ownerA: fx.userA, ownerB: fx.userB, enteredA: make(chan struct{}),
		renewB: make(chan wire.AWGDeviceLease, 1), releaseA: make(chan struct{}),
	}
	result := make(chan error, 1)
	go func() { result <- awgdevices.NewStore(pool).ReconcileDue(ctx, agent) }()
	defer func() {
		close(agent.releaseA)
		select {
		case err := <-result:
			if agent.badACK {
				if !errors.Is(err, errQueueACK) {
					t.Error("renewal failure not returned")
				}
			} else if err != nil {
				t.Error("queue reconciliation failed", err)
			}
		case <-time.After(5 * time.Second):
			cancel()
			t.Error("queue did not drain")
			return
		}
		if agent.legacy.Load() != 0 {
			t.Error("legacy fallback")
		}
		assertTimedAWGPhaseAndDeadlines(t, ctx, pool, fx.binding, fx.userA, "withdrawn")
	}()
	select {
	case cmd := <-agent.renewB:
		if cmd.PreviousExpiresAt != oldB.ExpiresAt || cmd.ExpiresAt <= oldB.ExpiresAt ||
			cmd.Snapshot.Version != oldB.Snapshot.Version || !hasTimedAWGDevice(cmd.Snapshot.Devices, second.DeviceID) {
			t.Fatal("wrong renewal while withdrawal blocked")
		}
		if err := waitForTimedQueueACK(ctx, pool, fx.binding, fx.userB, cmd, oldAttempt); err != nil {
			t.Fatal(err)
		}
		assertTimedAWGPhaseAndDeadlines(t, ctx, pool, fx.binding, fx.userA, "withdrawing")
	case <-time.After(5 * time.Second):
		var phase string
		var due bool
		var ttl int64
		err := pool.QueryRow(ctx, `SELECT phase,next_check_at<=now(),lease_expires_at-extract(epoch FROM now())::bigint FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2`, fx.binding, fx.userB).Scan(&phase, &due, &ttl)
		started := false
		select {
		case <-agent.enteredA:
			started = true
		default:
		}
		t.Fatalf("healthy owner did not renew while withdrawal RPC was blocked, scenario=%s withdrawal=%t phase=%s due=%t remaining=%d read=%t", scenario, started, phase, due, ttl, err == nil)
	}
}

func waitForTimedQueueACK(ctx context.Context, pool *pgxpool.Pool, binding, owner uuid.UUID, cmd wire.AWGDeviceLease, oldAttempt int64) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		var phase string
		var expires, attempt int64
		err := pool.QueryRow(ctx, `SELECT phase,lease_expires_at,lease_attempt
			FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2`, binding, owner).
			Scan(&phase, &expires, &attempt)
		if err == nil && phase == "active" && attempt == oldAttempt+1 && expires == cmd.ExpiresAt {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return errors.New("timed queue ACK was not committed in PostgreSQL")
		case <-ticker.C:
		}
	}
}
