package awgdevices_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	access "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func testAWGAckFence(t *testing.T, pool *pgxpool.Pool, fx awgReconcileFixture, peer awgdevices.Device) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store := awgdevices.NewStore(pool)
	agent := &reconcileAgent{}

	execAWGFixture(t, ctx, pool, `WITH marker AS MATERIALIZED (SELECT set_config('iceslab.awg_owner_writer','v1',true))
		UPDATE panel.awg_deliveries SET phase='active',confirmed_devices='{}',binding_digest='',next_check_at='epoch'
		FROM marker WHERE binding_id=$1 AND owner_id=$2`, fx.binding, fx.userB)
	execAWGFixture(t, ctx, pool, `UPDATE profile_node_bindings SET port=51821 WHERE id=$1`, fx.binding)
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("remove stale delivery on mismatched port: %v", err)
	}
	if got := agent.count(); got != 1 || len(agent.last().Devices) != 0 {
		t.Fatalf("stale delivery cleanup calls=%d devices=%d", got, len(agent.last().Devices))
	}
	execAWGFixture(t, ctx, pool, `UPDATE profile_node_bindings SET port=51820 WHERE id=$1`, fx.binding)
	forceAWGDue(t, ctx, pool, fx.binding)
	agent.clear()
	if err := store.ReconcileDue(ctx, agent); err != nil || agent.count() != 0 {
		t.Fatalf("old withdrawal was not cleared before first issue: err=%v calls=%d", err, agent.count())
	}

	t.Run("access_locks", func(t *testing.T) {
		testAWGAccessLocks(t, pool, fx, peer)
	})
	t.Run("shared_squad", func(t *testing.T) {
		testConcurrentAWGOwners(t, pool, fx, peer)
	})
	t.Run("membership", func(t *testing.T) {
		testAWGBlockedAck(t, pool, fx, peer, func(ctx context.Context) {
			execAWGFixture(t, ctx, pool, "DELETE FROM group_members WHERE user_id=$1 AND group_id=$2", fx.userB, fx.group)
		})
	})
	execAWGFixture(t, ctx, pool, "INSERT INTO group_members(user_id,group_id) VALUES($1,$2) ON CONFLICT DO NOTHING", fx.userB, fx.group)
	t.Run("device", func(t *testing.T) {
		testAWGBlockedAck(t, pool, fx, peer, func(ctx context.Context) {
			if _, err := store.Revoke(ctx, peer.Identity, peer.Revision); err != nil {
				t.Fatalf("revoke peer while final delivery update is blocked: %v", err)
			}
		})
	})
}

func testAWGBlockedAck(t *testing.T, pool *pgxpool.Pool, fx awgReconcileFixture, peer awgdevices.Device, revoke func(context.Context)) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	agent := &reconcileAgent{}
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}
	store := awgdevices.NewStore(pool)
	confirmAWGDevice(t, ctx, store, agent, target, peer)
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, peer.DeviceID) {
		t.Fatal("first peer issue did not contain exactly the requested peer")
	}
	agent.clear()

	locked := make(chan struct{})
	holderTx := make(chan pgx.Tx, 1)
	holderPID := make(chan int, 1)
	hookErr := make(chan error, 1)
	emptyWithdrawal := make(chan struct{})
	var lockedOnce, emptyOnce sync.Once
	agent.hook = func(cmd wire.AWGDeviceSnapshot) error {
		if len(cmd.Devices) == 0 {
			emptyOnce.Do(func() { close(emptyWithdrawal) })
			return nil
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			hookErr <- err
			lockedOnce.Do(func() { close(locked) })
			return err
		}
		var pid int
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			_ = tx.Rollback(ctx)
			hookErr <- err
			lockedOnce.Do(func() { close(locked) })
			return err
		}
		var phase string
		if err := tx.QueryRow(ctx, `SELECT phase FROM panel.awg_deliveries
			WHERE binding_id=$1 AND owner_id=$2 FOR UPDATE`, fx.binding, fx.userB).Scan(&phase); err != nil {
			_ = tx.Rollback(ctx)
			hookErr <- err
			lockedOnce.Do(func() { close(locked) })
			return err
		}
		if phase != "applying" {
			_ = tx.Rollback(ctx)
			hookErr <- fmt.Errorf("unexpected delivery phase %q while fencing ACK", phase)
			lockedOnce.Do(func() { close(locked) })
			return errors.New("unexpected delivery phase")
		}
		holderPID <- pid
		holderTx <- tx
		lockedOnce.Do(func() { close(locked) })
		return nil
	}

	result := make(chan struct {
		device awgdevices.Device
		err    error
	}, 1)
	go func() {
		device, err := store.ConfirmDevice(ctx, agent, target, peer.Identity)
		result <- struct {
			device awgdevices.Device
			err    error
		}{device: device, err: err}
	}()

	select {
	case <-locked:
	case err := <-hookErr:
		t.Fatalf("ACK fence failed before row lock: %v", err)
	case <-ctx.Done():
		t.Fatalf("ACK fence did not acquire row lock: %v", ctx.Err())
	}
	var pid int
	select {
	case pid = <-holderPID:
	case <-ctx.Done():
		t.Fatalf("ACK fence holder PID missing: %v", ctx.Err())
	}
	var lockTx pgx.Tx
	select {
	case lockTx = <-holderTx:
		defer func() { _ = lockTx.Rollback(context.Background()) }()
	case <-ctx.Done():
		t.Fatalf("ACK fence transaction missing: %v", ctx.Err())
	}
	if err := waitForAWGDeliveryUpdateBlock(ctx, pool, pid); err != nil {
		t.Fatal(err)
	}

	revoke(ctx)
	if err := lockTx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("release ACK fence row lock: %v", err)
	}
	got := <-result
	if got.err == nil || got.device != (awgdevices.Device{}) {
		t.Fatal("revoked peer was returned after ACK race")
	}
	select {
	case <-emptyWithdrawal:
	case <-ctx.Done():
		t.Fatalf("empty withdrawal was not sent after ACK race: %v", ctx.Err())
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "withdrawn")
}

func waitForAWGDeliveryUpdateBlock(ctx context.Context, pool *pgxpool.Pool, holderPID int) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity a
			WHERE a.datname=current_database()
			  AND a.query LIKE '%UPDATE panel.awg_deliveries%'
			  AND $1 = ANY(pg_blocking_pids(a.pid))
		)`, holderPID).Scan(&blocked)
		if err != nil {
			return fmt.Errorf("observe blocked AWG delivery update: %w", err)
		}
		if blocked {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("await blocked AWG delivery update: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func testAWGAccessLocks(t *testing.T, pool *pgxpool.Pool, fx awgReconcileFixture, peer awgdevices.Device) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal("start access lock owner")
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := access.LockAWGDeviceAccess(ctx, holder, fx.userB, fx.profile, fx.binding, fx.node); err != nil {
		t.Fatal("take access locks")
	}
	if err := access.CheckAWGDeviceAccess(ctx, holder, fx.userB, fx.profile, fx.binding, fx.node); err != nil {
		t.Fatal("expected valid fixture access")
	}
	for _, query := range []string{
		"SELECT group_id FROM group_members WHERE user_id=$1 FOR UPDATE NOWAIT",
		"SELECT id FROM users WHERE id=$1 FOR UPDATE NOWAIT",
	} {
		var dbErr *pgconn.PgError
		if _, err := pool.Exec(ctx, query, fx.userB); !errors.As(err, &dbErr) || dbErr.Code != "55P03" {
			t.Fatal("concurrent mutation was not fenced")
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal("release access locks")
	}
	// Hold the membership write fence briefly inside the ACK window. A
	// contender must not trigger a second agent command or a full removal.
	agent := &reconcileAgent{}
	released := make(chan error, 1)
	agent.hook = func(cmd wire.AWGDeviceSnapshot) error {
		if len(cmd.Devices) == 0 {
			return errors.New("unexpected withdrawal")
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("start concurrent lock: %w", err)
		}
		if err := access.LockMembership(ctx, tx, fx.userB); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		time.AfterFunc(75*time.Millisecond, func() { released <- tx.Rollback(context.Background()) })
		return nil
	}
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}
	confirmAWGDevice(t, ctx, awgdevices.NewStore(pool), agent, target, peer)
	select {
	case err := <-released:
		if err != nil {
			t.Fatal("release concurrent membership lock")
		}
	case <-ctx.Done():
		t.Fatal("membership lock was not released")
	}
	if agent.count() != 1 {
		t.Fatal("transient contention replayed an agent call")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "active")
}

type boundedAWGAgent struct {
	*reconcileAgent
	latest time.Time
}

func (a boundedAWGAgent) ReconcileAWGDevices(ctx context.Context, node uuid.UUID, cmd wire.AWGDeviceSnapshot) error {
	if end, ok := ctx.Deadline(); !ok || end.After(a.latest) {
		return errors.New("AWG request exceeds the allowed apply budget")
	}
	return a.reconcileAgent.ReconcileAWGDevices(ctx, node, cmd)
}

func testConcurrentAWGOwners(t *testing.T, pool *pgxpool.Pool, fx awgReconcileFixture, peer awgdevices.Device) {
	// Owner B already has a confirmed peer. Owner A takes the same squad
	// and profile locks after the command was sent, before B records its ACK.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	finished := make(chan error, 1)
	agent := &reconcileAgent{}
	agent.hook = func(cmd wire.AWGDeviceSnapshot) error {
		if len(cmd.Devices) != 1 || !hasAWGDevice(cmd.Devices, peer.DeviceID) {
			return errors.New("unexpected collateral withdrawal")
		}
		held, err := pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("start independent owner: %w", err)
		}
		if err := access.LockAWGDeviceAccess(ctx, held, fx.userA, fx.profile, fx.binding, fx.node); err != nil {
			_ = held.Rollback(ctx)
			return err
		}
		time.AfterFunc(800*time.Millisecond, func() { finished <- held.Rollback(context.Background()) })
		return nil
	}
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}
	bounded := boundedAWGAgent{reconcileAgent: agent, latest: time.Now().Add(61 * time.Second)}
	got, err := awgdevices.NewStore(pool).ConfirmDevice(ctx, bounded, target, peer.Identity)
	if err != nil || got != peer {
		t.Fatal("long caller timeout was not bounded or confirmation failed")
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal("release independent owner locks")
		}
	case <-ctx.Done():
		t.Fatal("owner A never released access locks")
	}
	if agent.count() != 1 {
		t.Fatal("independent owner caused a duplicate command or withdrawal")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "active")
}
