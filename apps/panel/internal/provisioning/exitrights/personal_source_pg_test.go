package exitrights

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

func TestResolvePersonalSourcePostgres(t *testing.T) {
	const database = "iceslab_personal_source_test"
	dsn := os.Getenv("ICESLAB_PERSONAL_SOURCE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_PERSONAL_SOURCE_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Path != "/"+database || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		t.Fatal("expected a dedicated loopback database URL without options")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		t.Fatal("expected an explicit loopback TCP port")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, `SELECT current_database() = $1
		AND inet_server_addr() = '127.0.0.1'::inet
		AND to_regnamespace('panel') IS NULL
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, database).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a nonempty or unexpected personal source database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.Default()); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	user, product, node := uuid.New(), uuid.New(), uuid.New()
	addressID := StableAddressID(node, "eth0", "10.77.0.11")
	input := LeaseRequest{
		OperationKey: "personal-source-proof",
		Request:      Request{UserID: user.String(), PoolID: "personal-pool", Product: product.String(), Protocol: "xray", ACL: ACL{PersonalProducts: boolSet(product.String()), PersonalIDs: boolSet(addressID.String())}},
		Candidate:    Candidate{ID: addressID.String(), PoolID: "personal-pool", NodeID: node.String(), PublicIP: "1.2.3.4", Scope: ScopePersonal, OwnerID: user.String(), Weight: 1, Capacity: 1, Healthy: true, Confirmed: true, State: AddressConfirmed},
		TTL:          time.Minute, Quarantine: time.Minute, Now: now,
	}
	store := newLeaseStoreAt(pool, now)
	lease, err := store.Reserve(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		lease, err = store.Apply(ctx, ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: side, PublicIP: lease.PublicIP}, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	lease, err = store.ConfirmExternalIP(ctx, ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP})
	if err != nil {
		t.Fatal(err)
	}
	lease, err = store.Activate(ctx, LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now)
	if err != nil {
		t.Fatal(err)
	}

	snapshot := personalSourceSnapshot(node, addressID.String(), "10.77.0.11", lease.PublicIP, now.Add(-time.Minute))
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolvePersonalSource(ctx, tx, uuid.MustParse(lease.ID), int64(lease.Version), product, user, node, snapshot, now)
	if err != nil || got.AddressID != addressID.String() || got.LocalIP != "10.77.0.11" || got.PublicIP != lease.PublicIP || !got.ExpiresAt.Equal(lease.ExpiresAt) {
		_ = tx.Rollback(ctx)
		t.Fatalf("resolved source=%+v err=%v", got, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	snapshot.Addresses[0].Observations[0].PublicIP = "1.2.3.5"
	snapshot.Addresses[0].Observations[1].PublicIP = "1.2.3.5"
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ResolvePersonalSource(ctx, tx, uuid.MustParse(lease.ID), int64(lease.Version), product, user, node, snapshot, now)
	if !errors.Is(err, ErrIPMismatch) {
		_ = tx.Rollback(ctx)
		t.Fatalf("changed inventory IP err=%v", err)
	}
	_ = tx.Rollback(ctx)

	awgUser, awgProduct, awgNode := uuid.New(), uuid.New(), uuid.New()
	awgAddressID := StableAddressID(awgNode, "eth0", "10.77.0.12")
	awgInput := LeaseRequest{
		OperationKey: "personal-source-proof-awg",
		Request:      Request{UserID: awgUser.String(), PoolID: "personal-pool-awg", Product: awgProduct.String(), Protocol: "amneziawg", ACL: ACL{PersonalProducts: boolSet(awgProduct.String()), PersonalIDs: boolSet(awgAddressID.String())}},
		Candidate:    Candidate{ID: awgAddressID.String(), PoolID: "personal-pool-awg", NodeID: awgNode.String(), PublicIP: "1.2.3.5", Scope: ScopePersonal, OwnerID: awgUser.String(), Weight: 1, Capacity: 1, Healthy: true, Confirmed: true, State: AddressConfirmed},
		TTL:          time.Minute, Quarantine: time.Minute, Now: now,
	}
	awgLease, err := store.Reserve(ctx, awgInput)
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		awgLease, err = store.Apply(ctx, ApplyReceipt{LeaseID: awgLease.ID, OperationKey: awgLease.OperationKey, Version: awgLease.Version, Side: side, PublicIP: awgLease.PublicIP}, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	awgLease, err = store.ConfirmExternalIP(ctx, ExternalIPProof{LeaseID: awgLease.ID, OperationKey: awgLease.OperationKey, Version: awgLease.Version, PublicIP: awgLease.PublicIP})
	if err != nil {
		t.Fatal(err)
	}
	awgLease, err = store.Activate(ctx, LeaseAction{LeaseID: awgLease.ID, OperationKey: awgLease.OperationKey, Version: awgLease.Version}, now)
	if err != nil {
		t.Fatal(err)
	}
	awgSnapshot := personalSourceSnapshot(awgNode, awgAddressID.String(), "10.77.0.12", awgLease.PublicIP, now.Add(-time.Minute))
	t.Run("AWG source is protocol scoped", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ResolveAWGSource(ctx, tx, uuid.MustParse(awgLease.ID), int64(awgLease.Version), awgProduct, awgUser, awgNode, awgSnapshot, now)
		if err != nil || got.AddressID != awgAddressID.String() || got.LocalIP != "10.77.0.12" || got.PublicIP != awgLease.PublicIP || !got.ExpiresAt.Equal(awgLease.ExpiresAt) {
			_ = tx.Rollback(ctx)
			t.Fatalf("resolved AWG source=%+v err=%v", got, err)
		}
		if _, err = ResolvePersonalSource(ctx, tx, uuid.MustParse(awgLease.ID), int64(awgLease.Version), awgProduct, awgUser, awgNode, awgSnapshot, now); !errors.Is(err, ErrNoAccess) {
			_ = tx.Rollback(ctx)
			t.Fatalf("Xray resolver accepted AWG lease: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
}
