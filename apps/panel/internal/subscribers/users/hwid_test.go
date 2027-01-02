package users_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

func seedHWIDUser(t *testing.T, pool *pgxpool.Pool) (uuid.UUID, string) {
	t.Helper()
	id := uuid.New()
	token := "test-hwid-" + hexOf(16)
	runHWIDSQL(t, pool, `INSERT INTO users (id, short_id, username, subscription_token, hysteria_password,
		amneziawg_private_key, amneziawg_public_key, naive_password, xray_uuid, updated_at)
		VALUES ($1, $2, $3, $4, 'test', 'test', 'test', 'test', $5, now())`, id, hexOf(4), "hwid-"+hexOf(5), token, uuid.New())
	cleanupHWIDSQL(t, pool, `DELETE FROM users WHERE id = $1`, id)
	return id, token
}

func runHWIDSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func cleanupHWIDSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Error(err)
		}
	})
}

func expectHWID(t *testing.T, result contract.HWIDCheck, err error, status string, active int, limit *int32) {
	t.Helper()
	sameLimit := (result.Limit == nil && limit == nil) ||
		(result.Limit != nil && limit != nil && *result.Limit == *limit)
	if err != nil || result.Status != status || result.Active != active || !sameLimit {
		t.Fatalf("HWID check: status=%s active=%d same limit=%t err=%v", result.Status, result.Active, sameLimit, err)
	}
}

func TestHWIDPolicyTouchesAndProjectsRegisteredDevices(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	id, token := seedHWIDUser(t, pool)
	for _, limit := range []int{0, 2, 4} {
		squad := uuid.New()
		runHWIDSQL(t, pool, `INSERT INTO groups (id, name, hwid_device_limit, updated_at) VALUES ($1, $2, $3, now())`,
			squad, "hwid-squad-"+hexOf(5), limit)
		cleanupHWIDSQL(t, pool, `DELETE FROM groups WHERE id = $1`, squad)
		runHWIDSQL(t, pool, `INSERT INTO group_members (user_id, group_id) VALUES ($1,$2)`, id, squad)
	}
	writer := users.NewHWIDWriter(pool)
	check := func(device, family string, cap int, status string, active int, limit *int32) {
		t.Helper()
		result, err := writer.Authorize(ctx, id, users.TokenSHA256(token), device, family, cap)
		expectHWID(t, result, err, status, active, limit)
	}
	snapshot := func() *contract.HWIDSnapshot {
		t.Helper()
		records, err := users.NewReader(pool).SnapshotUsers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range records {
			if row.ID == id.String() && row.HWID != nil {
				return row.HWID
			}
		}
		t.Fatal("user's HWID state missing")
		return nil
	}
	four := int32(4)
	check("", "", 2, "disabled", 0, &four)
	check("\x00", "", 2, "disabled", 0, &four)
	empty := snapshot()
	if empty.Limit == nil || *empty.Limit != four || empty.DeviceHashes == nil || len(empty.DeviceHashes) != 0 {
		t.Fatal("snapshot should contain a known empty device set and inherited limit")
	}

	const device = "synthetic-device-🧪"
	check(device, "first-family", 2, "allowed", 1, &four)
	check("other-device", "second-family", 2, "allowed", 2, &four)
	check("over-cap", "", 2, "denied", 2, &four)
	old := time.Date(2022, 1, 2, 3, 4, 5, 0, time.UTC)
	runHWIDSQL(t, pool, `UPDATE hwid_user_devices SET first_seen_at = $3, last_seen_at = $3 WHERE user_id = $1 AND hwid = $2`, id, device, old)
	check(device, "", 2, "allowed", 2, &four)
	var family string
	var firstSeen, lastSeen time.Time
	if err := pool.QueryRow(ctx, `SELECT client_family, first_seen_at, last_seen_at FROM hwid_user_devices WHERE user_id=$1 AND hwid=$2`, id, device).
		Scan(&family, &firstSeen, &lastSeen); err != nil {
		t.Fatal(err)
	}
	if family != "first-family" || !firstSeen.Equal(old) || !lastSeen.After(old) {
		t.Fatal("touch changed firstSeen or family, or did not advance lastSeen")
	}
	check(device, "new-family", 2, "allowed", 2, &four)
	if err := pool.QueryRow(ctx, `SELECT client_family FROM hwid_user_devices WHERE user_id=$1 AND hwid=$2`, id, device).Scan(&family); err != nil || family != "new-family" {
		t.Fatalf("touch with a new client family did not update it: %v", err)
	}

	runHWIDSQL(t, pool, `UPDATE users SET hwid_device_limit = 1 WHERE id = $1`, id)
	one := int32(1)
	check("not-known", "", 10, "denied", 2, &one)
	check(device, "", 10, "allowed", 2, &one)
	got := snapshot()
	want := []string{contract.HWIDDeviceHash(id, device), contract.HWIDDeviceHash(id, "other-device")}
	slices.Sort(want)
	if got.Limit == nil || *got.Limit != one || !slices.Equal(want, got.DeviceHashes) ||
		contract.HWIDDeviceHash(uuid.New(), device) == contract.HWIDDeviceHash(id, device) {
		t.Fatal("snapshot does not match the effective limit and scoped hashes")
	}

	runHWIDSQL(t, pool, `UPDATE users SET hwid_device_limit = 0 WHERE id = $1`, id)
	check("audit-cap", "", 2, "allowed", 0, nil)
	got = snapshot()
	if got.Limit != nil || !slices.Equal(want, got.DeviceHashes) {
		t.Fatal("audit cap enrolled another device or inherited a squad limit")
	}
	check("audit-below-cap", "", 3, "allowed", 0, nil)
	if len(snapshot().DeviceHashes) != 3 {
		t.Fatal("unlimited device below the system ceiling was not recorded")
	}

	runHWIDSQL(t, pool, `INSERT INTO hwid_user_devices (user_id, hwid)
		SELECT $1, 'legacy-' || n FROM generate_series(1, 1100) n`, id)
	if len(snapshot().DeviceHashes) != 1103 {
		t.Fatal("snapshot truncated previous registrations above the current ceiling")
	}
}

func TestHWIDTouchReceipt(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	id, token := seedHWIDUser(t, pool)
	runHWIDSQL(t, pool, `UPDATE users SET hwid_device_limit = 1 WHERE id = $1`, id)
	hash, writer := users.TokenSHA256(token), users.NewHWIDWriter(pool)
	check := func(device, wantStatus string, wantTouched bool) {
		t.Helper()
		result, err := writer.Authorize(ctx, id, hash, device, "touch-receipt", 10)
		if err != nil || result.Status != wantStatus || result.Touched != wantTouched {
			t.Fatalf("HWID touch receipt: status=%s touched=%t wantStatus=%s wantTouched=%t err=%v", result.Status, result.Touched, wantStatus, wantTouched, err)
		}
	}
	check("", "disabled", false)
	check("touch-device", "allowed", false)
	check("touch-device", "allowed", true)
	check("over-cap", "denied", false)
	runHWIDSQL(t, pool, `DELETE FROM hwid_user_devices WHERE user_id = $1 AND hwid = $2`, id, "touch-device")
	check("touch-device", "allowed", false)
}

func TestHWIDRepeatAndLastSlotDuringConcurrentAuthorization(t *testing.T) {
	pool := testPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	id, token := seedHWIDUser(t, pool)
	runHWIDSQL(t, pool, `UPDATE users SET hwid_device_limit = 2 WHERE id = $1`, id)
	hash, writer := users.TokenSHA256(token), users.NewHWIDWriter(pool)
	authorizeConcurrently := func(devices ...string) []contract.HWIDCheck {
		t.Helper()
		var wg sync.WaitGroup
		results := make([]contract.HWIDCheck, len(devices))
		errs := make([]error, len(devices))
		for i, device := range devices {
			wg.Go(func() {
				results[i], errs[i] = writer.Authorize(ctx, id, hash, device, "", 1000)
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		return results
	}
	for _, result := range authorizeConcurrently("same", "same", "same", "same") {
		two := int32(2)
		expectHWID(t, result, nil, "allowed", 1, &two)
	}
	results := authorizeConcurrently("last-a", "last-b")
	statuses := []string{results[0].Status, results[1].Status}
	slices.Sort(statuses)
	if !slices.Equal(statuses, []string{"allowed", "denied"}) {
		t.Fatalf("last slot outcomes: %v", statuses)
	}
	for _, result := range results {
		if result.Active != 2 {
			t.Fatal("reported count exceeded or lost a device")
		}
	}
}

func TestHWIDWaitsForFastifyKeyAndRechecksTheCurrentToken(t *testing.T) {
	pool := testPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	id, token := seedHWIDUser(t, pool)
	hold, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, id.String()); err != nil {
		t.Fatal(err)
	}
	writer := users.NewHWIDWriter(pool)
	done := make(chan error, 1)
	go func() {
		_, err := writer.Authorize(ctx, id, users.TokenSHA256(token), "queued-old-token", "", 10)
		done <- err
	}()
	if err := waitForHWIDWaiter(ctx, hold); err != nil {
		t.Fatal(err)
	}
	nextToken := "test-hwid-rotated-" + hexOf(16)
	if _, err := hold.Exec(ctx, `UPDATE users SET subscription_token = $2, sub_revoked_at = now() WHERE id = $1`,
		id, nextToken); err != nil {
		t.Fatal(err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, users.ErrHWIDUnauthorized) {
		t.Fatalf("queued old token: %v", err)
	}

	// Fastify performs HWID before emitting REVOKED in the public layer.
	hash := users.TokenSHA256(nextToken)
	result, err := writer.Authorize(ctx, id, hash, "current-token", "", 10)
	expectHWID(t, result, err, "allowed", 0, nil)
	runHWIDSQL(t, pool, `UPDATE users SET deleted_at = now() WHERE id = $1`, id)
	if _, err := writer.Authorize(ctx, id, hash, "deleted-user", "", 10); !errors.Is(err, users.ErrHWIDUnauthorized) {
		t.Fatalf("soft-deleted user: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM hwid_user_devices WHERE user_id=$1`, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unexpected writes from stale or deleted subject: count=%d err=%v", count, err)
	}
}

func waitForHWIDWaiter(ctx context.Context, holder pgx.Tx) error {
	for {
		var waiting bool
		if err := holder.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_locks w JOIN pg_locks h USING (locktype, database, classid, objid, objsubid)
			WHERE h.pid = pg_backend_pid() AND h.locktype = 'advisory' AND h.granted AND NOT w.granted
		)`).Scan(&waiting); err != nil {
			return fmt.Errorf("check HWID advisory wait: %w", err)
		}
		if waiting {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for HWID advisory lock: %w", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestHWIDReplayChecksAccessAndRollsBackWithJournal(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	id, token := seedHWIDUser(t, pool)
	hash := users.TokenSHA256(token)
	runHWIDSQL(t, pool, `UPDATE users SET hwid_device_limit=1 WHERE id=$1`, id)
	replay := func(tx pgx.Tx, tokenHash, device, family string) error {
		return users.ReplayHWIDEnrollment(ctx, tx, id, tokenHash, device, family, 10)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := replay(tx, users.TokenSHA256("old-test-token"), "stale-token", ""); err != nil {
			return err
		}
		if err := replay(tx, hash, "first-replay", "original"); err != nil {
			return err
		}
		return replay(tx, hash, "over-cap", "")
	}); err != nil {
		t.Fatal(err)
	}
	runHWIDSQL(t, pool, `UPDATE users SET sub_revoked_at=now(), hwid_device_limit=0 WHERE id=$1`, id)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := replay(tx, hash, "first-replay", "should-not-touch"); err != nil {
			return err
		}
		return replay(tx, hash, "revoked", "")
	}); err != nil {
		t.Fatal(err)
	}
	runHWIDSQL(t, pool, `UPDATE users SET sub_revoked_at=NULL, status='disabled' WHERE id=$1`, id)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return replay(tx, hash, "disabled", "")
	}); err != nil {
		t.Fatal(err)
	}
	runHWIDSQL(t, pool, `UPDATE users SET status='active' WHERE id=$1`, id)
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := replay(tx, hash, "rolled-back", ""); err != nil {
			return err
		}
		return replay(tx, hash, "malformed-family-fixture", strings.Repeat("a", 65))
	})
	if !errors.Is(err, users.ErrHWIDStorage) || strings.Contains(err.Error(), "malformed-family-fixture") {
		t.Fatalf("journal storage failure is not sanitized: %v", err)
	}
	var device, family string
	var total int
	err = pool.QueryRow(ctx, `SELECT min(hwid), min(client_family), count(*) FROM hwid_user_devices WHERE user_id=$1`, id).
		Scan(&device, &family, &total)
	if err != nil || total != 1 || device != "first-replay" || family != "original" {
		t.Fatalf("journal changed devices after stale, denied or rolled back replays: count=%d err=%v", total, err)
	}
}

// The cleanup job must leave a device at the exact boundary in place.
// Restrict the global prune query to a temporary table in this transaction.
func TestHWIDRetentionBoundary(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "CREATE TEMP TABLE hwid_user_devices AS TABLE public.hwid_user_devices WITH NO DATA"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO pg_temp"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 14, 3, 30, 0, 0, time.UTC)
	cutoff := at.Add(-90 * 24 * time.Hour)
	for i, name := range []string{"stale", "boundary", "recent"} {
		if _, err := tx.Exec(ctx, "INSERT INTO hwid_user_devices (hwid,last_seen_at) VALUES ($1,$2)", name, cutoff.Add(time.Duration(i-1)*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []int64{1, 0} {
		n, err := contract.PruneHWIDDevices(ctx, tx, at)
		if err != nil || n != want {
			t.Fatalf("prune %d: removed %d, want %d, error %v", i, n, want, err)
		}
	}
	var devices []string
	if err := tx.QueryRow(ctx, "SELECT array_agg(hwid ORDER BY hwid) FROM hwid_user_devices").Scan(&devices); err != nil || !slices.Equal(devices, []string{"boundary", "recent"}) {
		t.Fatalf("unexpected remaining devices %v, error %v", devices, err)
	}
}
