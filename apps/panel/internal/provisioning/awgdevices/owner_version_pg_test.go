package awgdevices_test

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestAWGOwnerVersionPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	pool, dsn := openAWGReconcilePostgres(t, ctx)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("bootstrap fresh AWG owner-version stand: %v", err)
	}

	fx := seedAWGReconcileFixture(t, ctx, pool)
	store := awgdevices.NewStore(pool)
	var telegramA int64 = 700000001
	var telegramB int64 = 700000002
	setAWGOwnerTelegram(t, ctx, pool, fx.userA, &telegramA)
	setAWGOwnerTelegram(t, ctx, pool, fx.userB, &telegramA)

	versionA := ownerVersion(t, ctx, store, fx.userA, telegramA)
	if versionA != ownerVersion(t, ctx, store, fx.userA, telegramA) {
		t.Fatal("repeating the same owner and Telegram pair changed the version")
	}
	setAWGOwnerTelegram(t, ctx, pool, fx.userA, &telegramA)
	if versionA != ownerVersion(t, ctx, store, fx.userA, telegramA) {
		t.Fatal("an UPDATE that keeps the same Telegram mapping changed the version")
	}
	versionB := ownerVersion(t, ctx, store, fx.userB, telegramA)
	if versionB <= 0 {
		t.Fatal("second user with the same Telegram ID has no positive owner version")
	}

	setAWGOwnerTelegram(t, ctx, pool, fx.userA, &telegramB)
	versionBumped := ownerVersion(t, ctx, store, fx.userA, telegramB)
	if versionBumped <= versionA {
		t.Fatal("Telegram relink did not advance the owner version")
	}
	if _, err := store.OwnerVersion(ctx, fx.userA, telegramA); err == nil {
		t.Fatal("old Telegram pair remained valid after relink")
	}

	setAWGOwnerTelegram(t, ctx, pool, fx.userA, &telegramA)
	versionRestored := ownerVersion(t, ctx, store, fx.userA, telegramA)
	if versionRestored <= versionBumped {
		t.Fatal("relinking back did not advance the owner version")
	}
	setAWGOwnerTelegram(t, ctx, pool, fx.userA, nil)
	if _, err := store.OwnerVersion(ctx, fx.userA, telegramA); err == nil {
		t.Fatal("NULL Telegram mapping still passed owner-version lookup")
	}
	setAWGOwnerTelegram(t, ctx, pool, fx.userA, &telegramA)
	if got := ownerVersion(t, ctx, store, fx.userA, telegramA); got <= versionRestored {
		t.Fatal("restoring a NULL Telegram mapping did not advance the owner version")
	}
	currentA := ownerVersion(t, ctx, store, fx.userA, telegramA)
	rollback, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin owner-version rollback fixture: %v", err)
	}
	if _, err := rollback.Exec(ctx, `UPDATE users SET telegram_id=$2,updated_at=clock_timestamp() WHERE id=$1`, fx.userA, telegramB); err != nil {
		_ = rollback.Rollback(ctx)
		t.Fatalf("update owner mapping in rollback fixture: %v", err)
	}
	if err := rollback.Rollback(ctx); err != nil {
		t.Fatalf("rollback owner mapping fixture: %v", err)
	}
	if got := ownerVersion(t, ctx, store, fx.userA, telegramA); got != currentA {
		t.Fatal("rolled-back Telegram mapping changed the owner version")
	}

	grantAWGProfile(t, ctx, pool, fx.group, fx.profile)
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}
	agent := &reconcileAgent{}
	activeIssue := ownerVersionIssue(fx.userA, fx.profile, uuid.NewSHA1(fx.profile, []byte("owner-version-active")), telegramA, currentA, 121)
	if _, err := store.ReserveForOwner(ctx, target, activeIssue); err != nil {
		t.Fatalf("reserve active owner device: %v", err)
	}
	active := findAWGOwnerVersionDevice(t, ctx, store, fx.userA, fx.profile, activeIssue.DeviceID)
	t.Run("issue requires the selected revision", func(t *testing.T) {
		issue := activeIssue
		issue.OperationID, issue.IssuedAt = uuid.New(), time.Now().Unix()
		issue.ExpectedRevision = active.Revision + 1
		params, err := store.IssueForOwner(ctx, agent, target, issue)
		if !errors.Is(err, awgdevices.ErrConflict) || params.DeviceID != uuid.Nil || agent.count() != 0 {
			t.Fatal("stale device revision reached the agent or returned client parameters")
		}
		var persisted bool
		if err := pool.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM panel.awg_owner_issues WHERE operation_id=$1)
			OR EXISTS (SELECT 1 FROM panel.awg_deliveries WHERE owner_id=$2 AND binding_id=$3)`,
			issue.OperationID, issue.OwnerID, target.BindingID).Scan(&persisted); err != nil || persisted {
			t.Fatal("stale device revision did not leave the operation and delivery untouched")
		}

		issue.ExpectedRevision = active.Revision
		params, err = store.IssueForOwner(ctx, agent, target, issue)
		if err != nil || params.DeviceID != active.DeviceID || params.Revision != active.Revision || agent.count() != 1 {
			t.Fatalf("issue at the current device revision failed: %v", err)
		}
	})

	pendingIssue := ownerVersionIssue(fx.userA, fx.profile, uuid.NewSHA1(fx.profile, []byte("owner-version-pending")), telegramA, currentA, 122)
	if _, err := store.ReserveForOwner(ctx, target, pendingIssue); err != nil {
		t.Fatalf("reserve pending owner device: %v", err)
	}
	pending := findAWGOwnerVersionDevice(t, ctx, store, fx.userA, fx.profile, pendingIssue.DeviceID)

	neighborIssue := ownerVersionIssue(fx.userB, fx.profile, uuid.NewSHA1(fx.profile, []byte("owner-version-neighbor")), telegramA, versionB, 123)
	if _, err := store.ReserveForOwner(ctx, target, neighborIssue); err != nil {
		t.Fatalf("reserve neighbor owner device: %v", err)
	}
	neighbor := findAWGOwnerVersionDevice(t, ctx, store, fx.userB, fx.profile, neighborIssue.DeviceID)
	confirmAWGDevice(t, ctx, store, agent, target, neighbor)

	before := snapshotAWGOwnerVersion(t, ctx, store, fx.userA, fx.profile)
	if len(before.Devices) != 2 || !hasSnapshotDevice(before, active.DeviceID) || !hasSnapshotDevice(before, pending.DeviceID) {
		t.Fatal("active and pending owner devices were not both present before relink")
	}

	setAWGOwnerTelegram(t, ctx, pool, fx.userA, &telegramB)
	after := snapshotAWGOwnerVersion(t, ctx, store, fx.userA, fx.profile)
	if len(after.Devices) != 0 {
		t.Fatal("owner relink left old active or pending devices in the snapshot")
	}
	if got := snapshotAWGOwnerVersion(t, ctx, store, fx.userB, fx.profile); len(got.Devices) != 1 || !hasSnapshotDevice(got, neighbor.DeviceID) {
		t.Fatal("relinking one user removed the neighbor's device")
	}
	currentRelinked := ownerVersion(t, ctx, store, fx.userA, telegramB)

	reuse := activeIssue
	reuse.OperationID = uuid.New()
	reuse.TelegramID = telegramB
	reuse.OwnerVersion = currentRelinked
	if _, err := store.ReserveForOwner(ctx, target, reuse); err == nil {
		t.Fatal("old device identity was reusable after the Telegram relink")
	}

	freshIssue := ownerVersionIssue(fx.userA, fx.profile, uuid.NewSHA1(fx.profile, []byte("owner-version-fresh")), telegramB, currentRelinked, 124)
	if _, err := store.ReserveForOwner(ctx, target, freshIssue); err != nil {
		t.Fatalf("reserve fresh owner device after relink: %v", err)
	}
	fresh := findAWGOwnerVersionDevice(t, ctx, store, fx.userA, fx.profile, freshIssue.DeviceID)
	if fresh.PeerIP == active.PeerIP || fresh.PeerIP == pending.PeerIP {
		t.Fatal("fresh owner device reused an old peer IP")
	}

	// New reservations do not bypass the missing withdrawal receipt.
	agent.clear()
	if _, err := store.ConfirmDevice(ctx, agent, target, fresh.Identity); !errors.Is(err, awgdevices.ErrDeliveryChanged) || agent.count() != 0 {
		t.Fatal("new owner reached the node before the old delivery had been withdrawn")
	}
	// The old active receipt is due, but the new owner epoch makes its roster
	// empty. Refusing that empty ACK must leave a retryable withdrawal, and a
	// fresh Store after restart must be able to finish it.
	agent.clear()
	agent.err = errors.New("synthetic owner-version ACK refusal")
	restarted := awgdevices.NewStore(pool)
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := restarted.ReconcileDue(ctx, agent); err == nil {
		t.Fatal("owner-version withdrawal refusal was silently accepted")
	}
	if got := agent.last().Devices; agent.count() != 1 || agent.last().UserID != fx.userA.String() || len(got) != 0 {
		t.Fatal("stale owner delivery did not send an empty withdrawal")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawing")
	pendingRevision := agent.last().Version
	agent.clear()
	restarted = awgdevices.NewStore(pool)
	if _, err := restarted.ConfirmDevice(ctx, agent, target, fresh.Identity); !errors.Is(err, awgdevices.ErrDeliveryChanged) || agent.count() != 0 {
		t.Fatal("new owner reached the node after a failed withdrawal")
	}
	if err := restarted.RetryWithdrawals(ctx, agent); err != nil {
		t.Fatalf("retry owner-version withdrawal: %v", err)
	}
	if got := agent.last().Devices; agent.count() != 1 || agent.last().Version != pendingRevision || agent.last().UserID != fx.userA.String() || len(got) != 0 {
		t.Fatal("retry withdrawal sent a non-empty device set")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawn")

	confirmAWGDevice(t, ctx, restarted, agent, target, fresh)
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, fresh.DeviceID) || hasAWGDevice(got, active.DeviceID) || hasAWGDevice(got, pending.DeviceID) {
		t.Fatal("fresh owner confirmation revived an old device")
	}
	if got := snapshotAWGOwnerVersion(t, ctx, restarted, fx.userB, fx.profile); len(got.Devices) != 1 || !hasSnapshotDevice(got, neighbor.DeviceID) {
		t.Fatal("neighbor device was not preserved after owner-version recovery")
	}
	t.Run("revoke while the agent ACK is in flight", func(t *testing.T) {
		agent.clear()
		var sentRevision int64
		agent.hook = func(cmd wire.AWGDeviceSnapshot) error {
			if !hasAWGDevice(cmd.Devices, fresh.DeviceID) {
				return nil
			}
			sentRevision = cmd.Version
			revoked, err := restarted.Revoke(ctx, fresh.Identity, fresh.Revision)
			if err != nil || !revoked.Revoked || revoked.Revision != fresh.Revision+1 {
				t.Fatalf("revoke the selected device before returning ACK: %v", err)
			}
			return nil
		}
		issue := freshIssue
		issue.OperationID, issue.IssuedAt = uuid.New(), time.Now().Unix()
		issue.ExpectedRevision = fresh.Revision
		params, err := restarted.IssueForOwner(ctx, agent, target, issue)
		if err == nil || params.DeviceID != uuid.Nil || params.DeliveryRevision != 0 {
			t.Fatal("ACK committed client parameters for a revoked device")
		}
		if got := agent.last(); sentRevision <= 0 || agent.count() != 2 || got.Version <= sentRevision || len(got.Devices) != 0 {
			t.Fatal("failed to fence and withdraw the old ACK")
		}
		assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawn")
	})
}

func ownerVersionIssue(owner, profile, device uuid.UUID, telegramID, version int64, seed byte) awgdevices.OwnerIssue {
	key := reconcileKey(seed)
	return awgdevices.OwnerIssue{
		Identity:    awgdevices.Identity{DeviceID: device, OwnerID: owner, ProfileID: profile},
		OperationID: uuid.New(), IssuedAt: time.Now().Unix(), TelegramID: telegramID, OwnerVersion: version,
		PublicKey: base64.StdEncoding.EncodeToString(key[:]),
	}
}

func ownerVersion(t *testing.T, ctx context.Context, store *awgdevices.Store, owner uuid.UUID, telegramID int64) int64 {
	t.Helper()
	got, err := store.OwnerVersion(ctx, owner, telegramID)
	if err != nil || got <= 0 {
		t.Fatalf("read owner version: %v", err)
	}
	return got
}

func setAWGOwnerTelegram(t *testing.T, ctx context.Context, pool *pgxpool.Pool, owner uuid.UUID, telegramID *int64) {
	t.Helper()
	var value any
	if telegramID != nil {
		value = *telegramID
	}
	result, err := pool.Exec(ctx, `UPDATE users SET telegram_id=$2,updated_at=clock_timestamp() WHERE id=$1`, owner, value)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("set AWG owner Telegram mapping: rows=%d err=%v", result.RowsAffected(), err)
	}
}

func findAWGOwnerVersionDevice(t *testing.T, ctx context.Context, store *awgdevices.Store, owner, profile, deviceID uuid.UUID) awgdevices.Device {
	t.Helper()
	snapshot := snapshotAWGOwnerVersion(t, ctx, store, owner, profile)
	for _, device := range snapshot.Devices {
		if device.DeviceID == deviceID {
			return device
		}
	}
	t.Fatalf("owner-version device %s missing from snapshot", deviceID)
	return awgdevices.Device{}
}

func snapshotAWGOwnerVersion(t *testing.T, ctx context.Context, store *awgdevices.Store, owner, profile uuid.UUID) awgdevices.Snapshot {
	t.Helper()
	got, err := store.Snapshot(ctx, owner, profile)
	if err != nil {
		t.Fatalf("read owner-version snapshot: %v", err)
	}
	return got
}

func hasSnapshotDevice(snapshot awgdevices.Snapshot, id uuid.UUID) bool {
	for _, device := range snapshot.Devices {
		if device.DeviceID == id {
			return true
		}
	}
	return false
}
