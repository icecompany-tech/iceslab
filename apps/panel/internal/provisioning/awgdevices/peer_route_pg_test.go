package awgdevices_test

import (
	"context"
	"errors"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"log/slog"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

// TestAWGPeerRoutePostgres proves that a confirmed route is scoped to one
// device/owner/profile/target and that changing one peer cannot authorize or
// move its confirmed neighbour. The stand is deliberately the same fresh,
// loopback-only stand used by TestAWGOwnerVersionPostgres.
func TestAWGPeerRoutePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	pool, dsn := openAWGReconcilePostgres(t, ctx)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("bootstrap fresh AWG peer-route stand: %v", err)
	}

	fx := seedAWGReconcileFixture(t, ctx, pool)
	store := awgdevices.NewStore(pool)
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}
	grantAWGProfile(t, ctx, pool, fx.group, fx.profile)
	const telegram int64 = 700000001
	setAWGOwnerTelegram(t, ctx, pool, fx.userA, ptrInt64(telegram))
	ownerVersion := ownerVersion(t, ctx, store, fx.userA, telegram)

	issueA := ownerVersionIssue(fx.userA, fx.profile, uuid.NewSHA1(fx.profile, []byte("peer-route-a")), telegram, ownerVersion, 141)
	issueB := ownerVersionIssue(fx.userA, fx.profile, uuid.NewSHA1(fx.profile, []byte("peer-route-b")), telegram, ownerVersion, 142)
	deviceA := reservePeerRouteDevice(t, ctx, store, target, issueA)
	deviceB := reservePeerRouteDevice(t, ctx, store, target, issueB)
	checkBusyReservation(t, ctx, pool, store, target, issueB, deviceB.Revision)
	assertPeerTargetRejected(t, ctx, pool, deviceA.Identity, "pending peer A was discovered before ACK")
	assertPeerTargetRejected(t, ctx, pool, deviceB.Identity, "pending peer B was discovered before ACK")
	t.Run("legacy allocation precedes device marker", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		check := func(owner uuid.UUID, want int) {
			t.Helper()
			profiles, err := awgdevices.DeviceProfiles(ctx, tx, owner)
			ids := profiles[fx.userA.String()]
			if err != nil || len(ids) != want || (want == 1 && ids[0] != fx.profile.String()) {
				t.Fatal("incorrect device profile scope")
			}
		}
		check(uuid.Nil, 1)
		check(fx.userA, 1)
		check(uuid.New(), 0)
		// This predicate must work even when the catalog cannot render
		// the AWG host yet and its prepared peer list is empty.
		if _, err := tx.Exec(ctx, "INSERT INTO amneziawg_peers(id,user_id,profile_id,ip) VALUES($1,$2,$3,'10.66.66.201')", uuid.New(), fx.userA, fx.profile); err != nil {
			t.Fatal(err)
		}
		check(fx.userA, 0)
		check(uuid.Nil, 0)
	})
	agent := &reconcileAgent{}

	issueA.OperationID, issueA.IssuedAt, issueA.ExpectedRevision = uuid.New(), time.Now().Unix(), deviceA.Revision
	paramsA, err := store.IssueForOwner(ctx, agent, target, issueA)
	if err != nil || paramsA.DeviceID != deviceA.DeviceID || len(agent.last().Devices) != 1 || !hasAWGDevice(agent.last().Devices, deviceA.DeviceID) {
		t.Fatalf("first peer ACK failed or included pending peer: %v", err)
	}
	refA := awgdevices.PeerRef{
		Identity:         deviceA.Identity,
		Target:           target,
		DeviceRevision:   deviceA.Revision,
		DeliveryRevision: paramsA.DeliveryRevision,
	}
	if got := resolvePeerRoute(t, ctx, pool, refA); got != deviceA.PeerIP {
		t.Fatalf("first peer route=%s want %s", got, deviceA.PeerIP)
	}
	refPending := awgdevices.PeerRef{Identity: deviceB.Identity, Target: target, DeviceRevision: deviceB.Revision, DeliveryRevision: paramsA.DeliveryRevision}
	if err := resolvePeerRouteError(t, ctx, pool, refPending); err == nil {
		t.Fatal("pending peer was accepted before its own ACK")
	}
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, deviceA.DeviceID) || hasAWGDevice(got, deviceB.DeviceID) {
		t.Fatal("pending peer changed the already confirmed peer roster")
	}
	assertPeerTargetRejected(t, ctx, pool, deviceB.Identity, "pending peer B was discovered before its ACK")

	issueB.OperationID, issueB.IssuedAt, issueB.ExpectedRevision = uuid.New(), time.Now().Unix(), deviceB.Revision
	paramsB, err := store.IssueForOwner(ctx, agent, target, issueB)
	if err != nil || paramsB.DeliveryRevision <= paramsA.DeliveryRevision {
		t.Fatalf("second peer ACK did not advance delivery revision: %v", err)
	}
	if got := agent.last().Devices; len(got) != 2 || !hasAWGDevice(got, deviceA.DeviceID) || !hasAWGDevice(got, deviceB.DeviceID) {
		t.Fatal("second ACK did not publish the complete two-peer roster")
	}
	refB := awgdevices.PeerRef{Identity: deviceB.Identity, Target: target, DeviceRevision: deviceB.Revision, DeliveryRevision: paramsB.DeliveryRevision}
	refACurrent := refA
	refACurrent.DeliveryRevision = paramsB.DeliveryRevision
	if got := resolvePeerRoute(t, ctx, pool, refACurrent); got != deviceA.PeerIP {
		t.Fatal("peer A changed after peer B ACK")
	}
	if got := resolvePeerRoute(t, ctx, pool, refB); got != deviceB.PeerIP {
		t.Fatal("peer B resolved an unexpected address")
	}
	assertPeerTargetExact(t, ctx, pool, deviceA.Identity, refACurrent, "peer A discovery after both ACKs")
	assertPeerTargetExact(t, ctx, pool, deviceB.Identity, refB, "peer B discovery after both ACKs")
	checkAmbiguousTarget(t, ctx, pool, refB)
	foreignIdentity := deviceB.Identity
	foreignIdentity.OwnerID = uuid.New()
	assertPeerTargetRejected(t, ctx, pool, foreignIdentity, "foreign identity was discovered")
	if err := resolvePeerRouteError(t, ctx, pool, refA); err == nil {
		t.Fatal("stale delivery revision remained accepted after the second ACK")
	}

	for name, mutate := range map[string]func(*awgdevices.PeerRef){
		"foreign owner":         func(ref *awgdevices.PeerRef) { ref.OwnerID = uuid.New() },
		"foreign profile":       func(ref *awgdevices.PeerRef) { ref.ProfileID = uuid.New() },
		"foreign node":          func(ref *awgdevices.PeerRef) { ref.NodeID = uuid.New() },
		"foreign binding":       func(ref *awgdevices.PeerRef) { ref.BindingID = uuid.New() },
		"foreign device":        func(ref *awgdevices.PeerRef) { ref.DeviceID = uuid.New() },
		"stale device revision": func(ref *awgdevices.PeerRef) { ref.DeviceRevision++ },
	} {
		t.Run(name, func(t *testing.T) {
			ref := refB
			mutate(&ref)
			if err := resolvePeerRouteError(t, ctx, pool, ref); err == nil {
				t.Fatal("foreign or stale peer reference was accepted")
			}
		})
	}

	if _, err := store.Revoke(ctx, deviceA.Identity, deviceA.Revision); err != nil {
		t.Fatalf("revoke peer A: %v", err)
	}
	assertPeerTargetRejected(t, ctx, pool, deviceA.Identity, "revoked peer A was discovered")
	if err := resolvePeerRouteError(t, ctx, pool, refACurrent); err == nil {
		t.Fatal("old peer A proof remained valid after revoke before the next ACK")
	}
	assertPeerTargetRejected(t, ctx, pool, deviceB.Identity, "roster reduction authorized a new route before its ACK")
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("reduce delivery after peer A revoke: %v", err)
	}
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, deviceB.DeviceID) || hasAWGDevice(got, deviceA.DeviceID) {
		t.Fatal("peer reduction did not preserve only the neighbour")
	}
	reducedRefB := refB
	reducedRefB.DeliveryRevision = agent.last().Version
	assertPeerTargetExact(t, ctx, pool, deviceB.Identity, reducedRefB, "peer B discovery after reduction")
	if got := resolvePeerRoute(t, ctx, pool, awgdevices.PeerRef{Identity: deviceB.Identity, Target: target, DeviceRevision: deviceB.Revision, DeliveryRevision: agent.last().Version}); got != deviceB.PeerIP {
		t.Fatal("neighbour route changed during peer reduction")
	}

	setAWGOwnerTelegram(t, ctx, pool, fx.userA, ptrInt64(700000002))
	assertPeerTargetRejected(t, ctx, pool, deviceB.Identity, "previous owner epoch identified a target")
	oldIssue := issueB
	oldIssue.OperationID, oldIssue.IssuedAt = uuid.New(), time.Now().Unix()
	if _, err := store.IssueForOwner(ctx, agent, target, oldIssue); err == nil {
		t.Fatal("old Telegram/owner-version proof remained valid after ACL relink")
	}
}

func reservePeerRouteDevice(t *testing.T, ctx context.Context, store *awgdevices.Store, target awgdevices.Target, issue awgdevices.OwnerIssue) awgdevices.Device {
	t.Helper()
	if _, err := store.ReserveForOwner(ctx, target, issue); err != nil {
		t.Fatalf("reserve peer-route device: %v", err)
	}
	return findAWGOwnerVersionDevice(t, ctx, store, issue.OwnerID, issue.ProfileID, issue.DeviceID)
}

func resolvePeerRoute(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ref awgdevices.PeerRef) netip.Addr {
	t.Helper()
	var got netip.Addr
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		got, err = awgdevices.ResolveConfirmedPeer(ctx, tx, ref)
		return err
	})
	if err != nil {
		t.Fatalf("resolve confirmed peer: %v", err)
	}
	return got
}

func resolvePeerRouteError(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ref awgdevices.PeerRef) error {
	t.Helper()
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		_, err := awgdevices.ResolveConfirmedPeer(ctx, tx, ref)
		return err
	})
}

func discoverPeerTarget(ctx context.Context, pool *pgxpool.Pool, identity awgdevices.Identity) (awgdevices.PeerRef, error) {
	var got awgdevices.PeerRef
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		got, err = awgdevices.ResolvePeerTarget(ctx, tx, identity)
		return err
	})
	return got, err
}

func assertPeerTargetRejected(t *testing.T, ctx context.Context, pool *pgxpool.Pool, identity awgdevices.Identity, message string) {
	t.Helper()
	got, err := discoverPeerTarget(ctx, pool, identity)
	if err == nil || got != (awgdevices.PeerRef{}) {
		t.Fatalf("%s: err=%v empty=%t", message, err, got == (awgdevices.PeerRef{}))
	}
}

func assertPeerTargetExact(t *testing.T, ctx context.Context, pool *pgxpool.Pool, identity awgdevices.Identity, want awgdevices.PeerRef, message string) {
	t.Helper()
	got, err := discoverPeerTarget(ctx, pool, identity)
	if err != nil || got != want {
		t.Fatalf("%s: err=%v exact=%t", message, err, got == want)
	}
}

func ptrInt64(v int64) *int64 { return &v }

// Re-reserving an existing device can meet a short membership edit.
// A busy lock is not a permanent denial. Cancellation must stop waiting
// without consuming this operation or changing the device revision.
func checkBusyReservation(t *testing.T, ctx context.Context, pool *pgxpool.Pool, store *awgdevices.Store, target awgdevices.Target, issue awgdevices.OwnerIssue, revision int64) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin membership lock")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := subscribers.LockMembership(ctx, tx, issue.OwnerID); err != nil {
		t.Fatal("hold membership lock")
	}
	issue.OperationID = uuid.New()
	short, cancel := context.WithTimeout(ctx, 125*time.Millisecond)
	defer cancel()
	if _, err := store.ReserveForOwner(short, target, issue); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("reservation did not wait for a busy membership lock until cancellation")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal("release membership lock")
	}
	if got, err := store.ReserveForOwner(ctx, target, issue); err != nil || got != revision {
		t.Fatal("cancelled reservation changed the device or consumed its operation")
	}
	if _, err := store.ReserveForOwner(ctx, target, issue); err == nil {
		t.Fatal("committed reservation replay accepted")
	}
}
