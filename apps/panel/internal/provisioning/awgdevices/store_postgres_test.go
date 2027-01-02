package awgdevices_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const (
	testDatabase = "iceslab_awg_devices_test"
	// The agent adds one to the configured subnet to get 10.66.66.1/24.
	testSubnet = "10.66.66.0/24"
)

func TestAWGDevicesPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	pool, dsn := openTestPostgres(t, ctx)
	if err := schema.MigratePublic(ctx, dsn, os.DirFS("../../../db/migrations")); err != nil {
		t.Fatalf("apply public Go migrations: %v", err)
	}
	owner, legacyOwner, otherOwner, profile := testID(1), testID(2), testID(3), testID(4)
	seedAWGOwner(t, ctx, pool, owner, 31)
	seedAWGOwner(t, ctx, pool, legacyOwner, 32)
	seedAWGOwner(t, ctx, pool, otherOwner, 33)
	seedAWGProfile(t, ctx, pool, profile)
	// This pre-existing legacy row is present before the private migration.
	execFixture(t, ctx, pool, `INSERT INTO amneziawg_peers (id,profile_id,user_id,ip)
		VALUES ($1,$2,$3,'10.66.66.2')`, testID(5), profile, legacyOwner)
	for range 2 {
		if err := schema.Up(ctx, dsn); err != nil {
			t.Fatalf("apply private Go migrations: %v", err)
		}
	}

	store := awgdevices.NewStore(pool)
	a := reservation(10, owner, profile, 3)
	b := reservation(11, owner, profile, 4)
	assertSnapshot(t, ctx, store, owner, profile, 0)

	legacyIP := a
	legacyIP.PeerIP = netip.MustParseAddr("10.66.66.2")
	assertReserveError(t, ctx, store, legacyIP, awgdevices.ErrConflict)
	legacyKey := a
	legacyKey.PublicKey = publicKey(32)
	assertReserveError(t, ctx, store, legacyKey, awgdevices.ErrConflict)
	for _, address := range []string{"10.66.66.0", "10.66.66.1", "10.66.66.255", "10.66.67.1"} {
		outside := a
		outside.PeerIP = netip.MustParseAddr(address)
		assertReserveError(t, ctx, store, outside, awgdevices.ErrInvalid)
	}
	invalidOwner := a
	invalidOwner.OwnerID = testID(90)
	assertReserveError(t, ctx, store, invalidOwner, awgdevices.ErrInvalid)
	invalidKey := a
	invalidKey.PublicKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	assertReserveError(t, ctx, store, invalidKey, awgdevices.ErrInvalid)
	assertSnapshot(t, ctx, store, owner, profile, 0)

	first := reserve(t, ctx, store, a)
	frames := []awgdevices.Snapshot{assertSnapshot(t, ctx, store, owner, profile, 1, first)}
	if got := reserve(t, ctx, store, a); got != first {
		t.Fatal("exact replay changed reservation")
	}
	assertSnapshot(t, ctx, store, owner, profile, 1, first)
	second := reserve(t, ctx, store, b)
	frames = append(frames, assertSnapshot(t, ctx, store, owner, profile, 2, first, second))

	duplicateID := reservation(10, otherOwner, profile, 8)
	assertReserveError(t, ctx, store, duplicateID, awgdevices.ErrConflict)
	duplicateKey := reservation(13, otherOwner, profile, 8)
	duplicateKey.PublicKey = b.PublicKey
	assertReserveError(t, ctx, store, duplicateKey, awgdevices.ErrConflict)
	duplicateIP := reservation(13, otherOwner, profile, 4)
	assertReserveError(t, ctx, store, duplicateIP, awgdevices.ErrConflict)
	assertSnapshot(t, ctx, store, otherOwner, profile, 0)
	assertSnapshot(t, ctx, store, owner, profile, 2, first, second)

	wrongOwner := a.Identity
	wrongOwner.OwnerID = otherOwner
	assertRevokeConflict(t, ctx, store, wrongOwner, first.Revision)
	wrongProfile := a.Identity
	wrongProfile.ProfileID = testID(91)
	assertRevokeConflict(t, ctx, store, wrongProfile, first.Revision)
	assertRevokeConflict(t, ctx, store, a.Identity, first.Revision+1)
	assertSnapshot(t, ctx, store, owner, profile, 2, first, second)

	// Two independent CAS calls can withdraw exactly once.
	revokes := make(chan error, 2)
	for range 2 {
		go func() {
			got, err := store.Revoke(ctx, a.Identity, first.Revision)
			if err == nil && (got.Reservation != a || got.Revision != 2 || !got.Revoked) {
				err = errors.New("wrong CAS result")
			}
			revokes <- err
		}()
	}
	checkOneWinner(t, <-revokes, <-revokes)
	frames = append(frames, assertSnapshot(t, ctx, store, owner, profile, 3, second))
	assertRevokeConflict(t, ctx, store, a.Identity, first.Revision)
	assertReserveError(t, ctx, store, a, awgdevices.ErrConflict)
	reusedID := reservation(10, owner, profile, 9)
	assertReserveError(t, ctx, store, reusedID, awgdevices.ErrConflict)
	reusedIP := reservation(14, owner, profile, 3)
	assertReserveError(t, ctx, store, reusedIP, awgdevices.ErrConflict)
	reusedKey := reservation(14, owner, profile, 9)
	reusedKey.PublicKey = a.PublicKey
	assertReserveError(t, ctx, store, reusedKey, awgdevices.ErrConflict)
	assertSnapshot(t, ctx, store, owner, profile, 3, second)

	if got := legacyPeer(t, ctx, pool, legacyOwner, profile); got != "10.66.66.2" {
		t.Fatal("Go legacy replay lost its original address")
	}
	if got := legacyPeer(t, ctx, pool, otherOwner, profile); got != "10.66.66.5" {
		t.Fatal("Go legacy allocator did not skip active and withdrawn reservations")
	}

	if got, err := store.Revoke(ctx, b.Identity, second.Revision); err != nil || !got.Revoked || got.Revision != 2 {
		t.Fatalf("revoke second device: %v", err)
	}
	frames = append(frames, assertSnapshot(t, ctx, store, owner, profile, 4))
	assertRevokeConflict(t, ctx, store, b.Identity, second.Revision)
	assertSnapshot(t, ctx, store, owner, profile, 4)

	t.Run("concurrent legacy and device allocation", func(t *testing.T) {
		profile := testID(42)
		seedAWGProfile(t, ctx, pool, profile)
		wanted := reservation(43, owner, profile, 2)
		legacyResult := make(chan string, 1)
		legacyFailure := make(chan error, 1)
		ready := make(chan struct{})
		go func() {
			<-ready
			ip, err := allocateLegacy(ctx, pool, legacyOwner, profile)
			legacyResult <- ip
			legacyFailure <- err
		}()
		close(ready)
		device, err := store.Reserve(ctx, wanted)
		address := <-legacyResult
		if err := <-legacyFailure; err != nil {
			t.Fatalf("legacy race allocation: %v", err)
		}
		switch {
		case err == nil && device.Reservation == wanted && address == "10.66.66.3":
			assertSnapshot(t, ctx, store, owner, profile, 1, device)
		case errors.Is(err, awgdevices.ErrConflict) && address == "10.66.66.2":
			assertSnapshot(t, ctx, store, owner, profile, 0)
		default:
			t.Fatalf("allocators did not serialize the shared address claim: %v", err)
		}
	})
	t.Run("concurrent device reservations", func(t *testing.T) {
		profile := testID(44)
		seedAWGProfile(t, ctx, pool, profile)
		changes := make(chan error, 2)
		for _, wanted := range []awgdevices.Reservation{reservation(45, owner, profile, 6), reservation(46, owner, profile, 6)} {
			go func() {
				_, err := store.Reserve(ctx, wanted)
				changes <- err
			}()
		}
		checkOneWinner(t, <-changes, <-changes)
		got, err := store.Snapshot(ctx, owner, profile)
		if err != nil || got.Version != 1 || len(got.Devices) != 1 {
			t.Fatalf("concurrent writes produced the wrong snapshot: %v", err)
		}
	})

	t.Run("all enabled bindings must share the profile pool and gateway", func(t *testing.T) {
		node, secondNode := testID(48), testID(49)
		binding, otherBinding := testID(50), testID(51)
		for i, id := range []uuid.UUID{node, secondNode} {
			execFixture(t, ctx, pool, `INSERT INTO nodes (id,name,address,protocol,heartbeat_secret,updated_at)
				VALUES ($1,$2,$3,'amneziawg','fixture',now())`, id, id.String(), []string{"192.0.2.42", "198.51.100.43"}[i])
		}
		execFixture(t, ctx, pool, `INSERT INTO profile_node_bindings (id,profile_id,node_id,port,transport,overrides)
			VALUES ($1,$3,$4,51820,'udp','{"subnet":"10.66.66.0/24"}'),
			       ($2,$3,$5,51820,'udp','{"subnet":"10.66.66.1/24"}')`, binding, otherBinding, profile, node, secondNode)
		wanted := reservation(52, owner, profile, 6)
		assertReserveError(t, ctx, store, wanted, awgdevices.ErrConflict)
		for _, override := range []string{`{"subnet":"10.66.67.0/24"}`, `{"subnet":"10.66.66.5/24"}`, `{"subnet":null}`} {
			execFixture(t, ctx, pool, `UPDATE profile_node_bindings SET overrides = $2::jsonb WHERE id=$1`, otherBinding, override)
			assertReserveError(t, ctx, store, wanted, awgdevices.ErrConflict)
		}
		assertSnapshot(t, ctx, store, owner, profile, 4)
		execFixture(t, ctx, pool, `UPDATE profile_node_bindings SET enabled=false WHERE id=$1`, otherBinding)
		device := reserve(t, ctx, store, wanted)
		assertSnapshot(t, ctx, store, owner, profile, 5, device)
	})
	t.Run("PSK commitment survives restart and revoke", func(t *testing.T) {
		profileID := testID(101)
		seedAWGProfile(t, ctx, pool, profileID)
		wanted := reservation(102, owner, profileID, 7)
		for _, v := range []string{"invalid", strings.Repeat("0", 64), strings.Repeat("A", 64)} {
			wanted.PSKSHA256 = v
			assertReserveError(t, ctx, store, wanted, awgdevices.ErrInvalid)
		}
		wanted.PSKSHA256 = strings.Repeat("b", 64)
		saved := reserve(t, ctx, store, wanted)
		// A pre-PSK writer can read the old projections but may not
		// claim a delivery, even the first one for a new binding.
		_, claimErr := pool.Exec(ctx, `INSERT INTO panel.awg_deliveries
          (binding_id,owner_id,node_id,profile_id,revision,phase,applying_device)
          VALUES($1,$2,$3,$4,1,'applying',$5)`, testID(104), owner, testID(105), profileID, wanted.DeviceID)
		var conflict *pgconn.PgError
		if !errors.As(claimErr, &conflict) || conflict.Code != "55000" {
			t.Fatal("legacy writer was not fenced on first grant")
		}
		restarted := awgdevices.NewStore(pool)
		assertSnapshot(t, ctx, restarted, owner, profileID, 1, saved)
		if reserve(t, ctx, restarted, wanted) != saved {
			t.Fatal("changed protected reservation")
		}
		different := wanted
		for _, v := range []string{"", strings.Repeat("c", 64)} {
			different.PSKSHA256 = v
			assertReserveError(t, ctx, restarted, different, awgdevices.ErrConflict)
		}
		duplicate := reservation(103, otherOwner, profileID, 8)
		duplicate.PSKSHA256 = wanted.PSKSHA256
		assertReserveError(t, ctx, restarted, duplicate, awgdevices.ErrConflict)
		revoked, err := restarted.Revoke(ctx, wanted.Identity, saved.Revision)
		if err != nil || !revoked.Revoked || revoked.PSKSHA256 != wanted.PSKSHA256 {
			t.Fatal("lost commitment on revoke")
		}
		assertReserveError(t, ctx, restarted, duplicate, awgdevices.ErrConflict)
		assertSnapshot(t, ctx, restarted, owner, profileID, 2)
	})
	t.Run("AWG device limit preserves exact replay", func(t *testing.T) {
		limitProfile := testID(60)
		execFixture(t, ctx, pool, `INSERT INTO profiles (id,name,protocol,config)
			VALUES ($1,$2,'amneziawg',jsonb_build_object('subnet','10.66.64.0/23'))`, limitProfile, limitProfile.String())
		makeReservation := func(i int) awgdevices.Reservation {
			raw := [32]byte{2, 0xa0, byte(i), byte(i >> 8), 4, 42, 23}
			key := base64.StdEncoding.EncodeToString(raw[:])
			offset := i
			ip := netip.AddrFrom4([4]byte{10, 66, byte(64 + offset/254), byte(2 + offset%254)})
			return awgdevices.Reservation{
				Identity:  awgdevices.Identity{DeviceID: uuid.NewSHA1(limitProfile, []byte{byte(i), byte(i >> 8)}), OwnerID: owner, ProfileID: limitProfile},
				PublicKey: key, PeerIP: ip,
			}
		}
		first := reserve(t, ctx, store, makeReservation(0))
		for i := 1; i < wire.AWGDeviceSnapshotMaxDevices; i++ {
			reserve(t, ctx, store, makeReservation(i))
		}
		if replay, err := store.Reserve(ctx, first.Reservation); err != nil || replay != first {
			t.Fatalf("exact replay at the device limit: %v", err)
		}
		assertReserveError(t, ctx, store, makeReservation(wire.AWGDeviceSnapshotMaxDevices), awgdevices.ErrConflict)
	})
	if !t.Failed() {
		exportSnapshots(t, owner, profile, frames)
	}
}

func openTestPostgres(t *testing.T, ctx context.Context) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("ICESLAB_AWG_DEVICES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh dedicated loopback PostgreSQL 16 database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		u.Path != "/"+testDatabase || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("requires the dedicated loopback AWG database with sslmode=disable")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid AWG test database configuration")
	}
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("open AWG test database")
	}
	t.Cleanup(pool.Close)
	var fresh bool
	err = pool.QueryRow(ctx, `SELECT current_database() = $1 AND inet_server_addr() = '127.0.0.1'::inet
		AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regnamespace('panel') IS NULL
		AND NOT EXISTS (SELECT 1 FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, testDatabase).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("refusing an unexpected or not-empty AWG test database")
	}
	return pool, dsn
}

func testID(n byte) uuid.UUID { return uuid.UUID{6: 0x40, 8: 0x80, 15: n} }

func publicKey(n byte) string {
	// This fixture is only a distinct, canonical 32-byte public value.
	key := [32]byte{2, n, 12: n + 4, 28: 42, 31: 23}
	return base64.StdEncoding.EncodeToString(key[:])
}

func reservation(id byte, owner, profile uuid.UUID, last byte) awgdevices.Reservation {
	return awgdevices.Reservation{
		Identity:  awgdevices.Identity{DeviceID: testID(id), OwnerID: owner, ProfileID: profile},
		PublicKey: publicKey(id), PeerIP: netip.AddrFrom4([4]byte{10, 66, 66, last}),
	}
}

func execFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, query, args...); err != nil {
		t.Fatal("insert synthetic AWG fixture")
	}
}

func seedAWGOwner(t *testing.T, ctx context.Context, pool *pgxpool.Pool, owner uuid.UUID, key byte) {
	t.Helper()
	execFixture(t, ctx, pool, `INSERT INTO users (id,short_id,username,subscription_token,hysteria_password,
		amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES ($1,$2,$3,$3,'fixture','fixture',$4,'fixture',$1,now())`, owner, owner.String()[24:], owner.String(), publicKey(key))
}

func seedAWGProfile(t *testing.T, ctx context.Context, pool *pgxpool.Pool, profile uuid.UUID) {
	t.Helper()
	execFixture(t, ctx, pool, `INSERT INTO profiles (id,name,protocol,config)
		VALUES ($1,$2,'amneziawg',jsonb_build_object('subnet',$3::text))`, profile, profile.String(), testSubnet)
}

func reserve(t *testing.T, ctx context.Context, store *awgdevices.Store, wanted awgdevices.Reservation) awgdevices.Device {
	t.Helper()
	got, err := store.Reserve(ctx, wanted)
	if err != nil || got.Reservation != wanted || got.Revision != 1 || got.Revoked {
		t.Fatalf("reserve AWG device: %v", err)
	}
	return got
}

func assertReserveError(t *testing.T, ctx context.Context, store *awgdevices.Store, wanted awgdevices.Reservation, conflict error) {
	t.Helper()
	if _, err := store.Reserve(ctx, wanted); !errors.Is(err, conflict) {
		t.Fatalf("AWG reservation refusal: got %v, want %v", err, conflict)
	}
}

func assertSnapshot(t *testing.T, ctx context.Context, store *awgdevices.Store, owner, profile uuid.UUID, version int64, want ...awgdevices.Device) awgdevices.Snapshot {
	t.Helper()
	got, err := store.Snapshot(ctx, owner, profile)
	if err != nil || got.Version != version || !slices.Equal(got.Devices, want) {
		t.Fatalf("AWG snapshot version=%d devices=%d, want version=%d devices=%d: %v",
			got.Version, len(got.Devices), version, len(want), err)
	}
	return got
}

func assertRevokeConflict(t *testing.T, ctx context.Context, store *awgdevices.Store, identity awgdevices.Identity, revision int64) {
	t.Helper()
	if _, err := store.Revoke(ctx, identity, revision); !errors.Is(err, awgdevices.ErrConflict) {
		t.Fatalf("AWG revoke refusal: %v", err)
	}
}

func legacyPeer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, owner, profile uuid.UUID) string {
	t.Helper()
	ip, err := allocateLegacy(ctx, pool, owner, profile)
	if err != nil {
		t.Fatalf("legacy allocation: %v", err)
	}
	return ip
}

func allocateLegacy(ctx context.Context, pool *pgxpool.Pool, owner, profile uuid.UUID) (string, error) {
	var ip string
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		allocated, err := subscribers.AllocateAWGPeers(ctx, tx, owner, []subscribers.AWGPeerRequest{{ProfileID: profile, Subnet: testSubnet}})
		if err != nil {
			return err
		}
		if allocated[profile].State != subscribers.AWGPeerReady {
			return errors.New("legacy reservation did not become ready")
		}
		ip = allocated[profile].IP
		return nil
	})
	return ip, err
}

func checkOneWinner(t *testing.T, a, b error) {
	t.Helper()
	aWon := a == nil && errors.Is(b, awgdevices.ErrConflict)
	bWon := b == nil && errors.Is(a, awgdevices.ErrConflict)
	if !aWon && !bWon {
		t.Fatalf("expected one committed change and one conflict: %v / %v", a, b)
	}
}
