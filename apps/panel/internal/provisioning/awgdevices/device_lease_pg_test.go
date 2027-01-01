package awgdevices_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func leaseTestProbe(_ context.Context, node, profile, binding uuid.UUID, digest string) (fleet.LeaseTargetCheck, error) {
	if node == uuid.Nil || profile == uuid.Nil || binding == uuid.Nil || len(digest) != 64 {
		return nil, errors.New("invalid readiness scope")
	}
	return func(context.Context, *fleet.Nodes) error { return nil }, nil
}

type timedAWGAgent struct {
	legacy          int
	calls           []wire.AWGDeviceLease
	failWithdrawals bool
}

func (a *timedAWGAgent) ReconcileAWGDevices(context.Context, uuid.UUID, wire.AWGDeviceSnapshot) error {
	a.legacy++
	return errors.New("unexpected v2 AWG delivery")
}

func (a *timedAWGAgent) ReconcileAWGDeviceLease(_ context.Context, _ uuid.UUID, cmd wire.AWGDeviceLease) error {
	copyCmd := cmd
	copyCmd.Snapshot.Devices = append([]wire.AWGDevice(nil), cmd.Snapshot.Devices...)
	a.calls = append(a.calls, copyCmd)
	if a.failWithdrawals && len(cmd.Snapshot.Devices) == 0 {
		return errors.New("synthetic timed withdrawal failure")
	}
	return nil
}

func TestAWGDeviceLeasePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	pool, dsn := openAWGReconcilePostgres(t, ctx)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("bootstrap fresh AWG stand: %v", err)
	}

	fx := seedAWGReconcileFixture(t, ctx, pool)
	store := awgdevices.NewStore(pool)
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}
	if store.VerifyDeviceLeases(ctx, target, fx.profile, false, leaseTestProbe) == nil || store.EnableDeviceLeases(ctx, target, fx.profile, true, leaseTestProbe) == nil {
		t.Fatal("missing enrollment or wrong generation")
	}
	moved := func(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, string) (fleet.LeaseTargetCheck, error) {
		return func(context.Context, *fleet.Nodes) error { return errors.New("target changed") }, nil
	}
	if store.EnableDeviceLeases(ctx, target, fx.profile, false, nil) == nil || store.EnableDeviceLeases(ctx, target, fx.profile, false, moved) == nil || store.VerifyDeviceLeases(ctx, target, fx.profile, false, leaseTestProbe) == nil {
		t.Fatal("missing proof or target drift enrolled binding")
	}
	if err := store.EnableDeviceLeases(ctx, target, fx.profile, false, leaseTestProbe); err != nil {
		t.Fatalf("enable AWG device leases: %v", err)
	}
	// An older writer can see an entirely new binding even when the
	// originally enrolled one no longer appears in its catalog.
	_, lateErr := pool.Exec(ctx, "INSERT INTO panel.awg_binding_modes(binding_id,node_id,profile_id,leased) VALUES($1,$2,$3,false) ON CONFLICT DO NOTHING", uuid.New(), fx.node, uuid.New())
	var pgErr *pgconn.PgError
	if !errors.As(lateErr, &pgErr) || pgErr.Code != "55000" {
		t.Fatal("late binding captured by legacy writer")
	}
	grantAWGProfile(t, ctx, pool, fx.group, fx.profile)
	agent := &timedAWGAgent{}

	first := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, 21, "10.66.66.21")
	if _, err := store.ConfirmDevice(ctx, agent, target, first.Identity); err != nil {
		t.Fatalf("first timed AWG grant: %v", err)
	}
	if agent.legacy != 0 || len(agent.calls) != 1 {
		t.Fatalf("first grant used legacy transport: v2=%d v3=%d", agent.legacy, len(agent.calls))
	}
	firstLease := agent.calls[0]
	assertTimedAWGLease(t, firstLease, 0)
	assertTimedAWGDeliveryRow(t, ctx, pool, fx.binding, fx.userA, firstLease, true)

	time.Sleep(1100 * time.Millisecond)
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := awgdevices.NewStore(pool).ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("renew unchanged timed AWG delivery: %v", err)
	}
	if len(agent.calls) != 2 {
		t.Fatalf("timed renewal calls=%d want 2", len(agent.calls))
	}
	renewed := agent.calls[1]
	if renewed.Snapshot.Version != firstLease.Snapshot.Version || renewed.PreviousExpiresAt != firstLease.ExpiresAt {
		t.Fatal("renewal changed the revision or lost the exact previous expiry")
	}
	assertTimedAWGLease(t, renewed, renewed.PreviousExpiresAt)
	assertTimedAWGDeliveryRow(t, ctx, pool, fx.binding, fx.userA, renewed, true)

	second := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, 22, "10.66.66.22")
	if _, err := store.ConfirmDevice(ctx, agent, target, second.Identity); err != nil {
		t.Fatalf("second timed AWG grant: %v", err)
	}
	if len(agent.calls) != 3 || len(agent.calls[2].Snapshot.Devices) != 2 {
		t.Fatalf("two-device timed grant calls=%d devices=%d", len(agent.calls), len(agent.calls[2].Snapshot.Devices))
	}
	activeTwo := agent.calls[2]
	if activeTwo.PreviousExpiresAt != 0 || activeTwo.Snapshot.Version <= renewed.Snapshot.Version {
		t.Fatal("new device did not create a fresh non-renewal revision")
	}
	assertTimedAWGLease(t, activeTwo, 0)

	pending := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, 23, "10.66.66.23")
	callsBeforePendingSweep := len(agent.calls)
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := awgdevices.NewStore(pool).ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("sweep with pending unconfirmed reservation: %v", err)
	}
	for _, cmd := range agent.calls[callsBeforePendingSweep:] {
		if hasTimedAWGDevice(cmd.Snapshot.Devices, pending.DeviceID) {
			t.Fatal("pending reservation was included in a timed delivery")
		}
	}
	if _, err := store.Revoke(ctx, pending.Identity, pending.Revision); err != nil {
		t.Fatalf("revoke pending timed reservation: %v", err)
	}

	callsBeforeReduction := len(agent.calls)
	if _, err := store.Revoke(ctx, first.Identity, first.Revision); err != nil {
		t.Fatalf("revoke first confirmed timed device: %v", err)
	}
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := awgdevices.NewStore(pool).ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("reduce timed delivery to the surviving device: %v", err)
	}
	if len(agent.calls) != callsBeforeReduction+1 {
		t.Fatalf("reduction calls=%d", len(agent.calls))
	}
	reduced := agent.calls[len(agent.calls)-1]
	if len(reduced.Snapshot.Devices) != 1 || !hasTimedAWGDevice(reduced.Snapshot.Devices, second.DeviceID) ||
		hasTimedAWGDevice(reduced.Snapshot.Devices, first.DeviceID) || hasTimedAWGDevice(reduced.Snapshot.Devices, pending.DeviceID) ||
		reduced.Snapshot.Version <= activeTwo.Snapshot.Version || reduced.PreviousExpiresAt != 0 {
		t.Fatal("reduction did not preserve only the surviving device at a new revision")
	}
	assertTimedAWGLease(t, reduced, 0)

	denyAWGProfile(t, ctx, pool, fx.group, fx.profile)
	agent.failWithdrawals = true
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := awgdevices.NewStore(pool).ReconcileDue(ctx, agent); err == nil {
		t.Fatal("timed withdrawal failure was accepted")
	}
	if len(agent.calls) == 0 {
		t.Fatal("timed withdrawal did not reach the v3 agent")
	}
	failedWithdrawal := agent.calls[len(agent.calls)-1]
	if len(failedWithdrawal.Snapshot.Devices) != 0 || failedWithdrawal.PreviousExpiresAt != 0 || failedWithdrawal.ExpiresAt != 0 {
		t.Fatal("withdrawal carried a timed grant")
	}
	assertTimedAWGPhaseAndDeadlines(t, ctx, pool, fx.binding, fx.userA, "withdrawing")

	agent.failWithdrawals = false
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := awgdevices.NewStore(pool).ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("retry timed withdrawal: %v", err)
	}
	if got := agent.calls[len(agent.calls)-1]; len(got.Snapshot.Devices) != 0 || got.PreviousExpiresAt != 0 || got.ExpiresAt != 0 {
		t.Fatal("successful withdrawal carried a timed grant")
	}
	assertTimedAWGPhaseAndDeadlines(t, ctx, pool, fx.binding, fx.userA, "withdrawn")
	checkTimedDeliveryFailures(t, ctx, pool, fx, target)
	checkTimedQueue(t, ctx, pool, fx, target)
}

func assertTimedAWGLease(t *testing.T, cmd wire.AWGDeviceLease, previous int64) {
	t.Helper()
	now := time.Now().Unix()
	if cmd.PreviousExpiresAt != previous || cmd.ExpiresAt <= now || cmd.ExpiresAt > now+120 {
		t.Fatalf("invalid timed lease window previous=%d expires=%d now=%d", cmd.PreviousExpiresAt, cmd.ExpiresAt, now)
	}
}

func assertTimedAWGDeliveryRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, binding, owner uuid.UUID, cmd wire.AWGDeviceLease, leased bool) {
	t.Helper()
	var gotLeased bool
	var expires, attempt, pending int64
	if err := pool.QueryRow(ctx, `SELECT leased,lease_expires_at,lease_attempt,lease_pending_until
		FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2`, binding, owner).
		Scan(&gotLeased, &expires, &attempt, &pending); err != nil {
		t.Fatal(err)
	}
	if gotLeased != leased || expires != cmd.ExpiresAt || attempt <= 0 || pending != 0 {
		t.Fatalf("timed delivery row leased=%t expires=%d attempt=%d pending=%d", gotLeased, expires, attempt, pending)
	}
}

func assertTimedAWGPhaseAndDeadlines(t *testing.T, ctx context.Context, pool *pgxpool.Pool, binding, owner uuid.UUID, wantPhase string) {
	t.Helper()
	var phase string
	var expires, pending int64
	if err := pool.QueryRow(ctx, `SELECT phase,lease_expires_at,lease_pending_until
		FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2`, binding, owner).
		Scan(&phase, &expires, &pending); err != nil {
		t.Fatal(err)
	}
	if phase != wantPhase || expires != 0 || pending != 0 {
		t.Fatalf("timed delivery phase=%q expires=%d pending=%d want %q with zero deadlines", phase, expires, pending, wantPhase)
	}
}

func hasTimedAWGDevice(devices []wire.AWGDevice, id uuid.UUID) bool {
	for _, device := range devices {
		if device.DeviceID == id.String() {
			return true
		}
	}
	return false
}
