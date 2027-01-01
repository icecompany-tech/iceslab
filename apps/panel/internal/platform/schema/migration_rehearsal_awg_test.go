package schema

import (
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type rehearsalAWGHistory struct {
	userID   uuid.UUID
	profileID uuid.UUID
	oldKey   string
	current  string
	deviceID uuid.UUID
	peerIP   netip.Addr
}

func seedRehearsalAWGHistory(t *testing.T, ctx context.Context, dsn string) rehearsalAWGHistory {
	t.Helper()
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open AWG migration rehearsal pool")
	}
	defer p.Close()

	state := rehearsalAWGHistory{userID: uuid.New(), profileID: uuid.New(), deviceID: uuid.New(), peerIP: netip.MustParseAddr("10.66.66.240")}
	state.oldKey = rehearsalAWGKey(241)
	state.current = rehearsalAWGKey(242)
	if _, err := p.Exec(ctx, `INSERT INTO users(id,short_id,username,subscription_token,status,enabled_protocols,
		hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,$2,'migration-rehearsal-awg','migration-rehearsal-awg','active','["amneziawg"]',
		'fixture','fixture-private',$3,'fixture',$1,now())`,
		state.userID, state.userID.String()[:8], state.oldKey); err != nil {
		t.Fatalf("seed AWG migration rehearsal user: %v", err)
	}
	if _, err := p.Exec(ctx, `UPDATE users SET amneziawg_public_key=$2 WHERE id=$1`, state.userID, state.current); err != nil {
		t.Fatalf("rotate AWG migration rehearsal user: %v", err)
	}
	assertRehearsalAWGKeyCounts(t, ctx, p, state, 1, 0)
	return state
}

func assertRehearsalAWGHistory(t *testing.T, ctx context.Context, dsn string, state rehearsalAWGHistory) {
	t.Helper()
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open restored AWG migration rehearsal pool")
	}
	defer p.Close()

	var current string
	if err := p.QueryRow(ctx, `SELECT amneziawg_public_key FROM users WHERE id=$1`, state.userID).Scan(&current); err != nil {
		t.Fatalf("read restored AWG migration rehearsal user: %v", err)
	}
	if current != state.current {
		t.Fatal("restored AWG account key changed")
	}
	assertRehearsalAWGKeyCounts(t, ctx, p, state, 1, 0)
	var hooks int
	if err := p.QueryRow(ctx, `WITH expected(rel,name,kind,handler) AS (
		VALUES
			('panel.awg_devices'::regclass,'prevent_awg_retired_account_key_reuse',7,'panel.prevent_awg_retired_account_key_reuse()'::regprocedure),
			('panel.awg_devices'::regclass,'check_awg_retired_account_key_insert_guard',7,'panel.prevent_awg_retired_account_key_reuse()'::regprocedure),
			('public.users'::regclass,'iceslab_guard_awg_retired_account_key',27,'panel.guard_awg_retired_account_key()'::regprocedure),
			('public.users'::regclass,'iceslab_awg_retired_account_key',25,'panel.remember_awg_retired_account_key()'::regprocedure)
		)
		SELECT count(*) FROM expected e
		WHERE EXISTS (
			SELECT FROM pg_trigger t
			WHERE t.tgrelid=e.rel AND t.tgname=e.name AND t.tgtype=e.kind
			  AND t.tgfoid=e.handler AND t.tgenabled IN ('O','A')
			  AND NOT t.tgisinternal AND t.tgattr::text='' AND t.tgqual IS NULL AND t.tgnargs=0
		)`).Scan(&hooks); err != nil {
		t.Fatalf("read restored AWG trigger readiness: %v", err)
	}
	if hooks != 4 {
		t.Fatalf("restored AWG trigger readiness=%d want 4", hooks)
	}
}

func assertRehearsalAWGKeyCounts(t *testing.T, ctx context.Context, p *pgxpool.Pool, state rehearsalAWGHistory, oldWant, currentWant int) {
	t.Helper()
	var oldCount, currentCount int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM panel.awg_retired_account_keys
		WHERE key_sha256=sha256(decode($1,'base64'))`, state.oldKey).Scan(&oldCount); err != nil {
		t.Fatalf("read old AWG migration fingerprint: %v", err)
	}
	if err := p.QueryRow(ctx, `SELECT count(*) FROM panel.awg_retired_account_keys
		WHERE key_sha256=sha256(decode($1,'base64'))`, state.current).Scan(&currentCount); err != nil {
		t.Fatalf("read current AWG migration fingerprint: %v", err)
	}
	if oldCount != oldWant || currentCount != currentWant {
		t.Fatal("AWG migration fingerprints do not match the expected history")
	}
}

func exerciseRehearsalAWGRotation(t *testing.T, ctx context.Context, dsn string, state rehearsalAWGHistory) {
	t.Helper()
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open restored AWG rotation pool")
	}
	defer p.Close()
	tx, err := p.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin restored AWG rotation transaction")
	}
	insert := `INSERT INTO panel.awg_devices
		(device_id,owner_id,profile_id,public_key,peer_ip,psk_sha256,owner_version)
		VALUES($1,$2,$3,$4,$5,'',panel.awg_owner_version($2::uuid))
		ON CONFLICT DO NOTHING RETURNING device_id`
	var got uuid.UUID
	err = tx.QueryRow(ctx, insert, state.deviceID, state.userID, state.profileID, state.oldKey, state.peerIP).Scan(&got)
	if !errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Rollback(ctx)
		t.Fatal("retired AWG key unexpectedly inserted during restore rehearsal")
	}
	independent := rehearsalAWGKey(244)
	if err := tx.QueryRow(ctx, insert, state.deviceID, state.userID, state.profileID, independent, state.peerIP).Scan(&got); err != nil || got != state.deviceID {
		_ = tx.Rollback(ctx)
		t.Fatal("fresh AWG key did not insert with the same device identity")
	}
	rotation := rehearsalAWGKey(243)
	if _, err := tx.Exec(ctx, `UPDATE users SET amneziawg_public_key=$2 WHERE id=$1`, state.userID, rotation); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal("rotate restored AWG account in rollback transaction")
	}
	var currentFingerprint bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM panel.awg_retired_account_keys
		WHERE key_sha256=sha256(decode($1,'base64'))
	)`, state.current).Scan(&currentFingerprint); err != nil || !currentFingerprint {
		_ = tx.Rollback(ctx)
		t.Fatal("restored AWG rotation did not retire the previous current key")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal("rollback restored AWG rotation transaction")
	}
	var devices int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM panel.awg_devices WHERE device_id=$1`, state.deviceID).Scan(&devices); err != nil {
		t.Fatalf("check rolled-back AWG device: %v", err)
	}
	if devices != 0 {
		t.Fatal("rolled-back AWG device insert remained")
	}
}

func rehearsalAWGKey(n byte) string {
	var raw [32]byte
	raw[0], raw[1], raw[2], raw[31] = 2, n, 42, 23
	return base64.StdEncoding.EncodeToString(raw[:])
}
