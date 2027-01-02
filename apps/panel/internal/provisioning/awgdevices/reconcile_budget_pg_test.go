package awgdevices_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type budgetAgent struct {
	t        *testing.T
	end      time.Time
	calls    int
	revision int64
}

func (a *budgetAgent) ReconcileAWGDevices(ctx context.Context, _ uuid.UUID, set wire.AWGDeviceSnapshot) error {
	a.t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok || deadline.After(a.end) {
		a.t.Fatal("recovery exceeded the parent job deadline")
	}
	a.calls++
	switch a.calls {
	case 1:
		if len(set.Devices) != 1 || a.end.Sub(deadline) < time.Second {
			a.t.Fatal("reduction did not reserve time for withdrawal")
		}
		a.revision = set.Version
		<-ctx.Done()
		return ctx.Err()
	case 2:
		if len(set.Devices) != 0 || set.Version != a.revision+1 || ctx.Err() != nil {
			a.t.Fatal("missing timely higher-revision withdrawal")
		}
		return nil
	default:
		a.t.Fatal("unexpected AWG delivery")
		return nil
	}
}

// The preceding two-worker sweep leaves both deliveries withdrawn. Re-authorize
// only the second owner. The squad grant remains present across status changes.
func testAWGReconcileBudget(t *testing.T, pool *pgxpool.Pool, fx awgReconcileFixture, survivor awgdevices.Device) {
	ctx := t.Context()
	store := awgdevices.NewStore(pool)
	agent := &reconcileAgent{}
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}
	confirmAWGDevice(t, ctx, store, agent, target, survivor)
	agent.clear()
	status := func(value string) {
		t.Helper()
		execAWGFixture(t, ctx, pool, "UPDATE nodes SET status=$1 WHERE id=$2", value, fx.node)
		forceAWGDue(t, ctx, pool, fx.binding)
		if err := store.ReconcileDue(ctx, agent); err != nil {
			t.Fatal("reconcile after node status change")
		}
	}
	// Synthetic operator decision for this exact confirmed delivery.
	// A harmless membership edit while offline is covered by parity.
	// This scenario exercises the separate, explicit withdrawal path.
	execAWGFixture(t, ctx, pool, `INSERT INTO panel.exit_lease_awg_grants
        (device_id,owner_id,profile_id,binding_id,entry_node_id,exit_node_id,product_id,lease_id,
         device_revision,delivery_revision,lease_version,version,revoked)
        SELECT $1,owner_id,profile_id,binding_id,node_id,$2,$3,$4,$5,revision,1,1,false
        FROM panel.awg_deliveries WHERE owner_id=$6 AND binding_id=$7`,
		survivor.DeviceID, uuid.New(), uuid.New(), uuid.New(), survivor.Revision, fx.userB, fx.binding)
	checkGrant := func(revoked bool, version int64) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT revoked=$2 AND version=$3 FROM panel.exit_lease_awg_grants WHERE device_id=$1`,
			survivor.DeviceID, revoked, version).Scan(&ok); err != nil || !ok {
			t.Fatal("unexpected decision after AWG roster transition")
		}
	}
	status("degraded")
	checkGrant(false, 1)
	if agent.count() != 0 {
		t.Fatal("degraded node lost otherwise valid access")
	}
	agent.hook = func(wire.AWGDeviceSnapshot) error {
		checkGrant(true, 2)
		return nil
	}
	status("offline")
	agent.hook = nil
	checkGrant(true, 2)
	if agent.count() != 1 || len(agent.last().Devices) != 0 {
		t.Fatal("offline node did not receive a withdrawal")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "withdrawn")
	status("online")
	checkGrant(true, 2)
	if agent.count() != 1 {
		t.Fatal("online status restored a withdrawn device")
	}
	sibling := reserveReconcileDevice(t, ctx, store, fx.userB, fx.profile, 19, "10.66.66.19")
	confirmAWGDevice(t, ctx, store, agent, target, sibling)
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, sibling.DeviceID) {
		t.Fatal("a fresh issue restored an unrequested device after withdrawal")
	}
	confirmAWGDevice(t, ctx, store, agent, target, survivor)
	checkGrant(true, 2)
	if len(agent.last().Devices) != 2 {
		t.Fatal("expected two peers before timed reduction")
	}
	if _, err := store.Revoke(ctx, sibling.Identity, sibling.Revision); err != nil {
		t.Fatal("revoke before timed reduction")
	}
	forceAWGDue(t, ctx, pool, fx.binding)
	deadline := time.Now().Add(3 * time.Second)
	job, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	transport := &budgetAgent{t: t, end: deadline}
	if err := store.ReconcileDue(job, transport); !errors.Is(err, context.DeadlineExceeded) || transport.calls != 2 || job.Err() != nil {
		t.Fatal("uncertain reduction was not fenced within the job")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "withdrawn")
	t.Run("explicit_issue_scope", func(t *testing.T) {
		testAWGIssueScope(t, pool, fx, survivor)
	})
}

// An explicit issue must neither reuse an in-flight claim nor inherit
// acknowledged devices from a different effective binding.
func testAWGIssueScope(t *testing.T, pool *pgxpool.Pool, fx awgReconcileFixture, survivor awgdevices.Device) {
	ctx := t.Context()
	store := awgdevices.NewStore(pool)
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}
	agent := &reconcileAgent{}
	other := reserveReconcileDevice(t, ctx, store, fx.userB, fx.profile, 20, "10.66.66.20")
	refuse := func() {
		t.Helper()
		siblingAgent := &reconcileAgent{}
		got, err := awgdevices.NewStore(pool).ConfirmDevice(ctx, siblingAgent, target, other.Identity)
		if !errors.Is(err, awgdevices.ErrDeliveryChanged) || got != (awgdevices.Device{}) || siblingAgent.count() != 0 {
			t.Fatal("a missing, stale or pending receipt authorized another issue")
		}
	}
	// Model the two database outcomes visible to compensation after a
	// missing COMMIT response, without disconnecting unrelated sessions.
	for _, delta := range []int{0, 1} {
		agent.clear()
		agent.hook = func(cmd wire.AWGDeviceSnapshot) error {
			if len(cmd.Devices) == 0 {
				return nil
			}
			execAWGFixture(t, ctx, pool, `WITH marker AS MATERIALIZED (SELECT set_config('iceslab.awg_owner_writer','v1',true))
			UPDATE panel.awg_deliveries SET phase='active',revision=revision+$3,confirmed_devices=ARRAY[$4::uuid],binding_digest=$5 FROM marker WHERE binding_id=$1 AND owner_id=$2`, fx.binding, fx.userB, delta, survivor.DeviceID, cmd.BindingDigest)
			return context.DeadlineExceeded
		}
		got, err := store.ConfirmDevice(ctx, agent, target, survivor.Identity)
		if got != (awgdevices.Device{}) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("ambiguous delivery returned a device")
		}
		if delta == 0 {
			if agent.count() != 2 || len(agent.last().Devices) != 0 {
				t.Fatal("same revision was not withdrawn")
			}
			assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "withdrawn")
		} else {
			if agent.count() != 1 {
				t.Fatal("compensation removed a newer authorization")
			}
			assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "active")
		}
	}
	agent.clear()
	agent.hook = func(wire.AWGDeviceSnapshot) error {
		refuse()
		return nil
	}
	confirmAWGDevice(t, ctx, store, agent, target, survivor)
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, survivor.DeviceID) {
		t.Fatal("a pending sibling request expanded the active roster")
	}
	agent.clear()
	execAWGFixture(t, ctx, pool, "UPDATE profile_node_bindings SET port=51821 WHERE id=$1", fx.binding)
	refuse()
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil || agent.count() != 1 || len(agent.last().Devices) != 0 {
		t.Fatal("changed binding was not withdrawn before reissue")
	}
	confirmAWGDevice(t, ctx, store, agent, target, other)
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, other.DeviceID) {
		t.Fatal("old binding devices reappeared after fresh issue")
	}
	execAWGFixture(t, ctx, pool, "UPDATE panel.awg_deliveries SET confirmed_devices='{}',binding_digest='' WHERE binding_id=$1 AND owner_id=$2", fx.binding, fx.userB)
	refuse()
}
