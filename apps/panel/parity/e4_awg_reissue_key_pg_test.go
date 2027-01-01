package parity_test

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type awgReissueTestEffects struct{}

func (awgReissueTestEffects) EnqueueUserUpdate(context.Context, pgx.Tx, users.UserUpdateEvent) error {
	return nil
}

func (awgReissueTestEffects) RecordUserAudit(context.Context, pgx.Tx, users.UserAudit) error {
	return nil
}

func TestAWGReissueCredentialsFencesPreviousKeyPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	pool, dsn := openAWGReissuePostgres(t, ctx)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "db", "migrations")), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("bootstrap fresh AWG stand: %v", err)
	}
	fx := seedAWGReissueFixture(t, ctx, pool)

	oldBytes := awgReissueKey(201)
	oldKey := base64.StdEncoding.EncodeToString(oldBytes[:])
	rollbackBytes := awgReissueKey(203)
	rollbackKey := base64.StdEncoding.EncodeToString(rollbackBytes[:])
	execAWGReissueFixture(t, ctx, pool, `UPDATE users
		SET amneziawg_private_key='fixture-private', amneziawg_public_key=$2
		WHERE id=$1`, fx.userA, oldKey)
	rollbackAWGKeyRotation(t, ctx, pool, fx.userA, oldKey, rollbackKey)
	assertAWGRetiredKey(t, ctx, pool, oldKey, false)

	store := awgdevices.NewStore(pool)
	stale := awgdevices.Reservation{
		Identity: awgdevices.Identity{
			DeviceID:  uuid.New(),
			OwnerID:   fx.userB,
			ProfileID: fx.profile,
		},
		PublicKey: oldKey,
		PeerIP:    netip.MustParseAddr("10.66.66.3"),
	}
	assertAWGReserveConflict(t, ctx, store, stale)

	writer := users.NewUserWriter(pool, awgReissueTestEffects{}, kernel.SystemClock{})
	if _, err := writer.ReissueCredentials(ctx, fx.userA); err != nil {
		t.Fatalf("reissue AWG credentials: %v", err)
	}
	var currentKey string
	if err := pool.QueryRow(ctx, `SELECT amneziawg_public_key FROM users WHERE id=$1`, fx.userA).Scan(&currentKey); err != nil {
		t.Fatalf("read reissued AWG key: %v", err)
	}
	if currentKey == "" || currentKey == oldKey {
		t.Fatal("credential reissue did not replace the AWG public key")
	}
	assertAWGRetiredKey(t, ctx, pool, oldKey, true)

	assertAWGReserveConflict(t, ctx, store, stale)
	var devices, deliveries int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel.awg_devices
		WHERE owner_id=$1 AND profile_id=$2`, fx.userB, fx.profile).Scan(&devices); err != nil {
		t.Fatalf("count conflicting AWG devices: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel.awg_deliveries
		WHERE owner_id=$1 AND profile_id=$2`, fx.userB, fx.profile).Scan(&deliveries); err != nil {
		t.Fatalf("count conflicting AWG deliveries: %v", err)
	}
	if devices != 0 || deliveries != 0 {
		t.Fatalf("conflicting reservation left devices=%d deliveries=%d", devices, deliveries)
	}
	snapshot, err := store.Snapshot(ctx, fx.userB, fx.profile)
	if err != nil {
		t.Fatalf("read B AWG snapshot: %v", err)
	}
	if snapshot.Version != 0 || len(snapshot.Devices) != 0 {
		t.Fatal("conflicting reservation changed B's AWG snapshot")
	}

	freshBytes := awgReissueKey(202)
	fresh := stale
	fresh.PublicKey = base64.StdEncoding.EncodeToString(freshBytes[:])
	rollbackAWGKeyRotation(t, ctx, pool, fx.userB, "", fresh.PublicKey)
	assertAWGRetiredKey(t, ctx, pool, fresh.PublicKey, false)
	if fresh.DeviceID != stale.DeviceID || fresh.PeerIP != stale.PeerIP {
		t.Fatal("fresh B reservation changed the device identity or peer address")
	}
	reserved, err := store.Reserve(ctx, fresh)
	if err != nil {
		t.Fatalf("reserve B with a fresh AWG key: %v", err)
	}
	if reserved.Reservation != fresh || reserved.Revision != 1 || reserved.Revoked {
		t.Fatal("fresh B AWG reservation returned an unexpected device")
	}
	replayed, err := store.Reserve(ctx, fresh)
	if err != nil || replayed != reserved {
		t.Fatal("repeating B's existing AWG reservation was not idempotent")
	}
	snapshot, err = store.Snapshot(ctx, fx.userB, fx.profile)
	if err != nil {
		t.Fatalf("read B AWG snapshot after fresh reservation: %v", err)
	}
	if snapshot.Version != 1 || len(snapshot.Devices) != 1 || snapshot.Devices[0] != reserved {
		t.Fatal("fresh B AWG reservation was not retained")
	}

	untouchedID := uuid.New()
	untouchedBytes := awgReissueKey(204)
	untouchedKey := base64.StdEncoding.EncodeToString(untouchedBytes[:])
	execAWGReissueFixture(t, ctx, pool, `INSERT INTO users(id,short_id,username,subscription_token,status,enabled_protocols,
		hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,$2,'awg-reissue-c','fixture-c','active','["amneziawg"]',
		'fixture','fixture-private',$3,'fixture',$1,now())`, untouchedID, untouchedID.String()[:8], untouchedKey)
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, untouchedID); err != nil {
		t.Fatalf("hard delete untouched AWG account: %v", err)
	}
	assertAWGRetiredKey(t, ctx, pool, untouchedKey, true)
	assertAWGReserveConflict(t, ctx, store, awgdevices.Reservation{
		Identity: awgdevices.Identity{
			DeviceID:  uuid.New(),
			OwnerID:   fx.userB,
			ProfileID: fx.profile,
		},
		PublicKey: untouchedKey,
		PeerIP:    netip.MustParseAddr("10.66.66.5"),
	})

	execAWGReissueFixture(t, ctx, pool, `UPDATE users SET amneziawg_public_key='legacy-key' WHERE id=$1`, fx.userA)
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, fx.userA); err != nil {
		t.Fatalf("hard delete user with legacy AWG key: %v", err)
	}
	var usersLeft int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE id=$1`, fx.userA).Scan(&usersLeft); err != nil {
		t.Fatalf("check hard-deleted user: %v", err)
	}
	if usersLeft != 0 {
		t.Fatal("hard-deleted user remained in the roster")
	}

	guardID := uuid.New()
	guardBytes := awgReissueKey(205)
	guardKey := base64.StdEncoding.EncodeToString(guardBytes[:])
	execAWGReissueFixture(t, ctx, pool, `INSERT INTO users(id,short_id,username,subscription_token,status,enabled_protocols,
		hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,$2,'awg-reissue-guard','fixture-guard','active','["amneziawg"]',
		'fixture','fixture-private',$3,'fixture',$1,now())`, guardID, guardID.String()[:8], guardKey)
	var retiredBefore int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel.awg_retired_account_keys`).Scan(&retiredBefore); err != nil {
		t.Fatalf("count retired AWG keys before trigger guard checks: %v", err)
	}
	guardRotationBytes := awgReissueKey(206)
	assertAWGUserTriggerLoss(t, ctx, pool, store, "iceslab_guard_awg_retired_account_key",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE users SET amneziawg_public_key=$2 WHERE id=$1`, guardID, base64.StdEncoding.EncodeToString(guardRotationBytes[:]))
			return err
		}, awgdevices.Reservation{
			Identity:  awgdevices.Identity{DeviceID: uuid.New(), OwnerID: guardID, ProfileID: fx.profile},
			PublicKey: awgTestKey(207),
			PeerIP:    netip.MustParseAddr("10.66.66.6"),
		})
	assertAWGUserTriggerLoss(t, ctx, pool, store, "iceslab_guard_awg_retired_account_key",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM users WHERE id=$1`, guardID)
			return err
		}, awgdevices.Reservation{
			Identity:  awgdevices.Identity{DeviceID: uuid.New(), OwnerID: guardID, ProfileID: fx.profile},
			PublicKey: awgTestKey(208),
			PeerIP:    netip.MustParseAddr("10.66.66.7"),
		})
	assertAWGUserTriggerLoss(t, ctx, pool, store, "iceslab_awg_retired_account_key",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE users SET amneziawg_public_key=$2 WHERE id=$1`, guardID, awgTestKey(212))
			return err
		}, awgdevices.Reservation{
			Identity:  awgdevices.Identity{DeviceID: uuid.New(), OwnerID: guardID, ProfileID: fx.profile},
			PublicKey: awgTestKey(213),
			PeerIP:    netip.MustParseAddr("10.66.66.8"),
		})
	assertAWGUserTriggerLoss(t, ctx, pool, store, "iceslab_awg_retired_account_key",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM users WHERE id=$1`, guardID)
			return err
		}, awgdevices.Reservation{
			Identity:  awgdevices.Identity{DeviceID: uuid.New(), OwnerID: guardID, ProfileID: fx.profile},
			PublicKey: awgTestKey(214),
			PeerIP:    netip.MustParseAddr("10.66.66.9"),
		})
	assertAWGDeviceTriggerLoss(t, ctx, pool, store, "prevent_awg_retired_account_key_reuse", awgdevices.Reservation{
		Identity:  awgdevices.Identity{DeviceID: uuid.New(), OwnerID: guardID, ProfileID: fx.profile},
		PublicKey: awgTestKey(209),
		PeerIP:    netip.MustParseAddr("10.66.66.10"),
	})
	assertAWGDeviceTriggerLoss(t, ctx, pool, store, "check_awg_retired_account_key_insert_guard", awgdevices.Reservation{
		Identity:  awgdevices.Identity{DeviceID: uuid.New(), OwnerID: guardID, ProfileID: fx.profile},
		PublicKey: awgTestKey(210),
		PeerIP:    netip.MustParseAddr("10.66.66.11"),
	})
	var guardKeyAfter string
	var retiredAfter int
	if err := pool.QueryRow(ctx, `SELECT amneziawg_public_key FROM users WHERE id=$1`, guardID).Scan(&guardKeyAfter); err != nil {
		t.Fatalf("read guarded AWG account after rollback: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel.awg_retired_account_keys`).Scan(&retiredAfter); err != nil {
		t.Fatalf("count retired AWG keys after trigger guard checks: %v", err)
	}
	if guardKeyAfter != guardKey || retiredAfter != retiredBefore {
		t.Fatal("trigger guard rollback changed the key or retired-key rows")
	}
}

func assertAWGReserveConflict(t *testing.T, ctx context.Context, store *awgdevices.Store, wanted awgdevices.Reservation) {
	t.Helper()
	got, err := store.Reserve(ctx, wanted)
	if !errors.Is(err, awgdevices.ErrConflict) {
		t.Fatalf("AWG reservation did not return conflict: %v", err)
	}
	if got != (awgdevices.Device{}) {
		t.Fatal("conflicting AWG reservation returned a partial device")
	}
}

func assertAWGRetiredKey(t *testing.T, ctx context.Context, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, publicKey string, want bool) {
	t.Helper()
	var got bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM panel.awg_retired_account_keys
		WHERE key_sha256=sha256(decode($1,'base64'))
	)`, publicKey).Scan(&got); err != nil {
		t.Fatalf("read retired AWG key fingerprint: %v", err)
	}
	if got != want {
		t.Fatal("unexpected retired AWG key fingerprint state")
	}
}

func assertAWGUserTriggerLoss(t *testing.T, ctx context.Context, pool interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}, store *awgdevices.Store, trigger string, operation func(context.Context, pgx.Tx) error, wanted awgdevices.Reservation) {
	t.Helper()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin AWG history guard transaction: %v", err)
	}
	if err := disableAWGTrigger(ctx, tx, trigger); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("disable AWG history trigger: %v", err)
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT awg_hook_install`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("savepoint AWG history hook install: %v", err)
	}
	_, err = tx.Exec(ctx, `SELECT panel.install_awg_retired_account_key_hook()`)
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" {
		_ = tx.Rollback(ctx)
		t.Fatal("AWG history hook installation did not fail with SQLSTATE 55000")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT awg_hook_install`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("rollback AWG hook install savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT awg_user_operation`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("savepoint AWG user operation: %v", err)
	}
	err = operation(ctx, tx)
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" {
		_ = tx.Rollback(ctx)
		t.Fatal("AWG user operation did not fail with SQLSTATE 55000")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT awg_user_operation`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("rollback AWG user operation savepoint: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback AWG history guard transaction: %v", err)
	}
	reserved, err := store.Reserve(ctx, wanted)
	if err != nil || reserved.Revision != 1 || reserved.Revoked {
		t.Fatal("normal AWG issuance did not recover after trigger rollback")
	}
}

func assertAWGDeviceTriggerLoss(t *testing.T, ctx context.Context, pool interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}, store *awgdevices.Store, trigger string, wanted awgdevices.Reservation) {
	t.Helper()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin AWG device trigger transaction: %v", err)
	}
	if err := disableAWGTrigger(ctx, tx, trigger); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("disable AWG device trigger: %v", err)
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT awg_hook_install`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("savepoint AWG device hook install: %v", err)
	}
	_, err = tx.Exec(ctx, `SELECT panel.install_awg_retired_account_key_hook()`)
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" {
		_ = tx.Rollback(ctx)
		t.Fatal("AWG device hook installation did not fail with SQLSTATE 55000")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT awg_hook_install`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("rollback AWG device hook savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT awg_device_insert`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("savepoint AWG device insert: %v", err)
	}
	_, err = sqlcgen.New(tx).InsertAWGDevice(ctx, sqlcgen.InsertAWGDeviceParams{
		DeviceID: wanted.DeviceID, OwnerID: wanted.OwnerID, ProfileID: wanted.ProfileID,
		PublicKey: wanted.PublicKey, PeerIp: wanted.PeerIP,
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		t.Fatal("missing AWG device trigger did not yield pgx.ErrNoRows")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT awg_device_insert`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("rollback AWG device insert savepoint: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback AWG device trigger transaction: %v", err)
	}
	reserved, err := store.Reserve(ctx, wanted)
	if err != nil || reserved.Revision != 1 || reserved.Revoked {
		t.Fatal("normal AWG issuance did not recover after device trigger rollback")
	}
}

func disableAWGTrigger(ctx context.Context, tx pgx.Tx, trigger string) error {
	var statement string
	switch trigger {
	case "iceslab_guard_awg_retired_account_key":
		statement = `ALTER TABLE public.users DISABLE TRIGGER iceslab_guard_awg_retired_account_key`
	case "iceslab_awg_retired_account_key":
		statement = `ALTER TABLE public.users DISABLE TRIGGER iceslab_awg_retired_account_key`
	case "prevent_awg_retired_account_key_reuse":
		statement = `ALTER TABLE panel.awg_devices DISABLE TRIGGER prevent_awg_retired_account_key_reuse`
	case "check_awg_retired_account_key_insert_guard":
		statement = `ALTER TABLE panel.awg_devices DISABLE TRIGGER check_awg_retired_account_key_insert_guard`
	default:
		return errors.New("unknown AWG history trigger")
	}
	_, err := tx.Exec(ctx, statement)
	return err
}

func awgTestKey(n byte) string {
	key := awgReissueKey(n)
	return base64.StdEncoding.EncodeToString(key[:])
}

func rollbackAWGKeyRotation(t *testing.T, ctx context.Context, pool interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}, owner uuid.UUID, expected, rotated string) {
	t.Helper()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin AWG key rotation transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET amneziawg_public_key=$2 WHERE id=$1`, owner, rotated); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("rotate AWG key in rollback transaction: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback AWG key rotation: %v", err)
	}
	var current string
	if err := pool.QueryRow(ctx, `SELECT amneziawg_public_key FROM users WHERE id=$1`, owner).Scan(&current); err != nil {
		t.Fatalf("read AWG key after rollback: %v", err)
	}
	if current != expected {
		t.Fatal("rolled-back AWG key rotation changed the committed key")
	}
}

const awgReissueTestDatabase = "iceslab_awg_devices_test"

type awgReissueFixture struct {
	userA, userB, profile uuid.UUID
}

func seedAWGReissueFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool) awgReissueFixture {
	t.Helper()
	fx := awgReissueFixture{userA: uuid.New(), userB: uuid.New(), profile: uuid.New()}
	node, binding := uuid.New(), uuid.New()
	serverKey := awgTestKey(200)
	cfg := `{"serverPublicKey":"` + serverKey + `","subnet":"10.66.66.0/24","obfuscation":{"jc":4,"jmin":40,"jmax":70,"s1":72,"s2":56,"s3":32,"s4":16,"h1":100,"h2":200,"h3":300,"h4":400}}`
	execAWGReissueFixture(t, ctx, pool, `INSERT INTO users(id,short_id,username,subscription_token,status,enabled_protocols,
		hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,$2,$3,$4,'active','["amneziawg"]','fixture','','','fixture',$1,now()),
		      ($5,$6,$7,$8,'active','["amneziawg"]','fixture','','','fixture',$5,now())`,
		fx.userA, fx.userA.String()[:8], "awg-reissue-a", "fixture-a", fx.userB, fx.userB.String()[:8], "awg-reissue-b", "fixture-b")
	execAWGReissueFixture(t, ctx, pool, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,'awg-reissue-node','192.0.2.14','online','fixture',now(),now())`, node)
	execAWGReissueFixture(t, ctx, pool, `INSERT INTO profiles(id,name,protocol,config) VALUES($1,'AWG1','amneziawg',$2::jsonb)`, fx.profile, cfg)
	execAWGReissueFixture(t, ctx, pool, `INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport)
		VALUES($1,$2,$3,51820,'udp')`, binding, fx.profile, node)
	return fx
}

func awgReissueKey(n byte) [32]byte {
	var key [32]byte
	key[0], key[1], key[2], key[31] = 2, n, 42, 23
	return key
}

func execAWGReissueFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, query, args...); err != nil {
		t.Fatalf("AWG fixture SQL: %v", err)
	}
}

func openAWGReissuePostgres(t *testing.T, ctx context.Context) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("ICESLAB_AWG_DEVICES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh dedicated loopback PostgreSQL 16 database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		u.Path != "/"+awgReissueTestDatabase || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("requires the dedicated loopback AWG database with sslmode=disable")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil || config.ConnConfig.Host != "127.0.0.1" || config.ConnConfig.Database != awgReissueTestDatabase || len(config.ConnConfig.Fallbacks) != 0 {
		t.Fatal("invalid AWG reissue database configuration")
	}
	config.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("open AWG reissue database")
	}
	t.Cleanup(pool.Close)
	var fresh bool
	err = pool.QueryRow(ctx, `SELECT current_database()=$1
		AND inet_server_addr()='127.0.0.1'::inet
		AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regclass('public.users') IS NULL
		AND to_regnamespace('panel') IS NULL
		AND to_regnamespace('panel_scheduler') IS NULL
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, awgReissueTestDatabase).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("refusing an unexpected or non-fresh AWG reissue database")
	}
	return pool, dsn
}
