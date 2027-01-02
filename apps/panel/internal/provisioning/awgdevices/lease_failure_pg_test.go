package awgdevices_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type deadlineAgent struct {
	legacy int
	calls  []wire.AWGDeviceLease
	handle func(wire.AWGDeviceLease) error
}

func (a *deadlineAgent) ReconcileAWGDevices(context.Context, uuid.UUID, wire.AWGDeviceSnapshot) error {
	a.legacy++
	return errors.New("v2 downgrade")
}
func (a *deadlineAgent) ReconcileAWGDeviceLease(_ context.Context, _ uuid.UUID, c wire.AWGDeviceLease) error {
	a.calls = append(a.calls, c)
	if a.handle != nil {
		return a.handle(c)
	}
	return nil
}

func checkTimedDeliveryFailures(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fx awgReconcileFixture, target awgdevices.Target) {
	t.Helper()
	store := awgdevices.NewStore(pool)
	// Enrolment is durable and bound to this node and profile.
	if store.EnableDeviceLeases(ctx, target, fx.profile, false, leaseTestProbe) != nil ||
		store.EnableDeviceLeases(ctx, target, uuid.New(), false, leaseTestProbe) == nil {
		t.Fatal("lease binding enrollment drifted")
	}
	grantAWGProfile(t, ctx, pool, fx.group, fx.profile)
	d := reserveReconcileDevice(t, ctx, store, fx.userB, fx.profile, 67, "10.66.66.68")
	// Even an older owner-aware worker must not start a v2 grant.
	_, err := pool.Exec(ctx, `WITH writer AS MATERIALIZED (SELECT set_config('iceslab.awg_owner_writer','v1',true))
	INSERT INTO panel.awg_deliveries(binding_id,owner_id,node_id,profile_id,revision,phase)
	SELECT $1,$2,$3,$4,1,'applying' FROM writer`, fx.binding, fx.userB, fx.node, fx.profile)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
		t.Fatal("v2 writer accepted by enrolled binding")
	}
	agent := &deadlineAgent{}
	until := time.Now().UTC().Add(40 * time.Second)
	execAWGFixture(t, ctx, pool, `UPDATE users SET expire_at=$2 WHERE id=$1`, fx.userB, until)
	agent.handle = func(c wire.AWGDeviceLease) error {
		if len(c.Snapshot.Devices) > 0 {
			if c.ExpiresAt != until.Unix() {
				t.Fatal("account deadline not passed to node")
			}
			// Permission shrinks between dispatch and receipt.
			execAWGFixture(t, ctx, pool, `UPDATE users SET expire_at=clock_timestamp()+interval '12 seconds' WHERE id=$1`, fx.userB)
		}
		return nil
	}
	if _, err = store.ConfirmDevice(ctx, agent, target, d.Identity); err == nil || len(agent.calls) != 2 ||
		len(agent.calls[1].Snapshot.Devices) != 0 || agent.calls[1].Snapshot.Version <= agent.calls[0].Snapshot.Version {
		t.Fatal("shortened entitlement did not fence a late receipt")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "withdrawn")
	agent.handle = func(c wire.AWGDeviceLease) error {
		if len(c.Snapshot.Devices) > 0 {
			return errors.New("unsupported v3")
		}
		return nil
	}
	if _, err = store.ConfirmDevice(ctx, agent, target, d.Identity); err == nil || agent.legacy != 0 || len(agent.calls) != 4 {
		t.Fatal("unsupported transport downgraded or left an unconfirmed grant")
	}
	agent.handle = nil
	execAWGFixture(t, ctx, pool, `UPDATE users SET expire_at=NULL WHERE id=$1`, fx.userB)
	if _, err = store.ConfirmDevice(ctx, agent, target, d.Identity); err != nil {
		t.Fatal("new explicit grant failed", err)
	}
	// A live receipt is readable and the logical deadline bounds route TTL.
	ref := awgdevices.PeerRef{Identity: d.Identity, Target: target, DeviceRevision: d.Revision, DeliveryRevision: agent.calls[4].Snapshot.Version}
	check := func(left time.Time, want bool) {
		t.Helper()
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			_, err := awgdevices.CheckPeerContinuityUntil(ctx, tx, ref, left)
			return err
		})
		if (err == nil) != want {
			t.Fatal("route deadline did not match confirmed grant", err)
		}
	}
	check(time.Unix(agent.calls[4].ExpiresAt, 0), true)
	check(time.Unix(agent.calls[4].ExpiresAt+1, 0), false)
	// End the account after ACK. Even a still-live kernel TTL cannot
	// authorize a route, and a restart sweeps it as a withdrawal.
	execAWGFixture(t, ctx, pool, `UPDATE users SET expire_at=clock_timestamp()-interval '1 second' WHERE id=$1`, fx.userB)
	check(time.Time{}, false)
	forceAWGDue(t, ctx, pool, fx.binding)
	if awgdevices.NewStore(pool).ReconcileDue(ctx, agent) != nil || agent.legacy != 0 || len(agent.calls) != 6 ||
		agent.calls[5].ExpiresAt != 0 || len(agent.calls[5].Snapshot.Devices) != 0 {
		t.Fatal("expired permission reopened")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userB, "withdrawn")
}
