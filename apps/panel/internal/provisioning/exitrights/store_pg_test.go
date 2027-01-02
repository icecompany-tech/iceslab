package exitrights

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/jackc/pgx/v5/pgxpool"
)

func newLeaseStoreAt(pool *pgxpool.Pool, now time.Time) *Store {
	store := NewStore(pool)
	store.now = func() time.Time { return now }
	return store
}

func TestExitLeaseStorePostgres(t *testing.T) {
	dsn := os.Getenv("ICESLAB_EXIT_LEASE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_EXIT_LEASE_TEST_DATABASE_URL for iceslab_exit_lease_test")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed == nil {
		t.Fatal("ICESLAB_EXIT_LEASE_TEST_DATABASE_URL must be a valid URL")
	}
	port, portErr := strconv.Atoi(parsed.Port())
	if portErr != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() != "127.0.0.1" || port < 1 || port > 65535 || parsed.Path != "/iceslab_exit_lease_test" || parsed.RawQuery != "" || parsed.Fragment != "" {
		t.Fatal("ICESLAB_EXIT_LEASE_TEST_DATABASE_URL must be a loopback URL with a valid TCP port for the named fresh database without query or fragment")
	}
	ctx := context.Background()
	guardPool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var fresh bool
	if err := guardPool.QueryRow(ctx, `SELECT current_database() = 'iceslab_exit_lease_test'
		AND inet_server_addr() = '127.0.0.1'::inet
		AND to_regclass('public.users') IS NULL
		AND to_regnamespace('panel') IS NULL`).Scan(&fresh); err != nil || !fresh {
		guardPool.Close()
		t.Fatal("refusing to bootstrap anything except the fresh dedicated loopback database")
	}
	guardPool.Close()
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), nil); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel.exit_leases").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("fresh database guard: exit_leases has %d rows", count)
	}

	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	firstInput := leaseTestInput("pg-op-1", "pg-user", now)
	store := newLeaseStoreAt(pool, now)
	first, err := store.Reserve(ctx, firstInput)
	if err != nil {
		t.Fatal(err)
	}
	changedQuarantine := firstInput
	changedQuarantine.Quarantine += time.Second
	if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, changedQuarantine); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("durable changed quarantine replay err=%v", err)
	}
	unhealthy := firstInput
	unhealthy.Candidate.Healthy = false
	if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, unhealthy); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("durable unhealthy candidate replay err=%v", err)
	}
	missing := firstInput
	missing.Candidates = []Candidate{{ID: "different-candidate"}}
	if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, missing); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("durable missing catalog candidate replay err=%v", err)
	}
	replay, err := newLeaseStoreAt(pool, now).Reserve(ctx, firstInput)
	if err != nil || replay.ID != first.ID || replay.Version != first.Version {
		t.Fatalf("durable replay=%+v err=%v", replay, err)
	}
	stricter := firstInput
	stricter.Now = first.ExpiresAt
	if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, stricter); !errors.Is(err, ErrExpired) {
		t.Fatalf("caller expiry boundary ignored: %v", err)
	}
	t.Run("replay_expires_waiting_for_row_lock", func(t *testing.T) {
		testReplayExpiryAfterLock(t, pool, firstInput, first)
	})
	secondInput := leaseTestInput("pg-op-2", "pg-user-2", now)
	secondInput.Candidate.PublicIP = first.PublicIP
	secondInput.Candidate.ID = "different-candidate"
	secondInput.Request.ACL.PersonalIDs = boolSet("different-candidate")
	if _, err := store.Reserve(ctx, secondInput); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("same canonical IP conflict err=%v", err)
	}

	first, err = store.Apply(ctx, ApplyReceipt{LeaseID: first.ID, OperationKey: first.OperationKey, Version: first.Version, Side: LeaseSideEntry, PublicIP: first.PublicIP}, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err = store.Apply(ctx, ApplyReceipt{LeaseID: first.ID, OperationKey: first.OperationKey, Version: first.Version, Side: LeaseSideExit, PublicIP: first.PublicIP}, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err = store.ConfirmExternalIP(ctx, ExternalIPProof{LeaseID: first.ID, OperationKey: first.OperationKey, Version: first.Version, PublicIP: first.PublicIP})
	if err != nil {
		t.Fatal(err)
	}
	first, err = store.Activate(ctx, LeaseAction{LeaseID: first.ID, OperationKey: first.OperationKey, Version: first.Version}, now)
	if err != nil || first.State != LeaseActive {
		t.Fatalf("activate=%+v err=%v", first, err)
	}
	denied := firstInput.Request
	denied.Product = "revoked"
	denied.ACL = ACL{}
	first, err = store.Reauthorize(ctx, LeaseAction{LeaseID: first.ID, OperationKey: first.OperationKey, Version: first.Version}, denied)
	if !errors.Is(err, ErrNoAccess) || first.State != LeaseWithdrawing {
		t.Fatalf("durable ACL denial lease=%+v err=%v", first, err)
	}
	if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, firstInput); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("durable revoked lease replay err=%v", err)
	}
	if _, err := store.Release(ctx, LeaseAction{LeaseID: first.ID, OperationKey: first.OperationKey, Version: first.Version, Now: now.Add(10 * time.Minute)}); !errors.Is(err, ErrCleanupIncomplete) {
		t.Fatalf("release before cleanup err=%v", err)
	}
	receivedAt := time.Date(2026, 12, 27, 10, 5, 0, 0, time.UTC)
	store.now = func() time.Time { return receivedAt }
	receipt := CleanupReceipt{
		LeaseID: first.ID, OperationKey: first.OperationKey, Version: first.Version, PublicIP: first.PublicIP,
		Side: LeaseSideEntry, SessionsClosed: true, ForwardsClosed: true, At: receivedAt.Add(-time.Minute),
	}
	first, err = store.Cleanup(ctx, receipt)
	if err != nil || first.State != LeaseWithdrawing || !first.Cleaned[LeaseSideEntry].At.Equal(receivedAt) {
		t.Fatalf("durable entry cleanup=%+v err=%v", first, err)
	}
	receipt.Side = LeaseSideExit
	receipt.At = receivedAt.Add(-5 * time.Minute)
	first, err = store.Cleanup(ctx, receipt)
	until := receivedAt.Add(firstInput.Quarantine)
	if err != nil || first.State != LeaseQuarantine || !first.QuarantineUntil.Equal(until) {
		t.Fatalf("durable quarantine=%+v err=%v", first, err)
	}
	early := until.Add(-time.Microsecond)
	release := LeaseAction{LeaseID: first.ID, OperationKey: first.OperationKey, Version: first.Version, Now: until}
	if _, err := newLeaseStoreAt(pool, early).Release(ctx, release); !errors.Is(err, ErrLeaseState) {
		t.Fatalf("caller bypassed durable quarantine: %v", err)
	}
	release.Now = early
	if _, err := newLeaseStoreAt(pool, until).Release(ctx, release); !errors.Is(err, ErrLeaseState) {
		t.Fatalf("early durable quarantine release err=%v", err)
	}
	release.Now = time.Time{}
	first, err = newLeaseStoreAt(pool, until).Release(ctx, release)
	if err != nil || first.State != LeaseReleased || !first.QuarantineUntil.Equal(until) {
		t.Fatalf("durable release=%+v err=%v", first, err)
	}
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		if got := first.Cleaned[side].At; !got.Equal(receivedAt) {
			t.Fatalf("persisted %s cleanup timestamp=%v, want %v", side, got, receivedAt)
		}
	}
	if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, firstInput); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("operation tombstone replay err=%v", err)
	}
	testLeaseReauthorizationPostgres(t, pool)
}
