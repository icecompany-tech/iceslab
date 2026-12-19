package users_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

// A database with the old backend's tables: CI migrates one.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	u := os.Getenv("PANEL_TEST_DATABASE_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PANEL_TEST_DATABASE_URL is not set in CI")
		}
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func hexOf(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// The snapshot is equal to the database: every field a reader hands out is the
// column the old backend wrote, a deleted user is not there, membership is listed.
func TestTheSnapshotRecordsAreTheRows(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	squadID, liveID, deletedID, xray := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	token := "tok-" + hexOf(16)
	expire := time.Date(2027, 1, 2, 3, 4, 5, 678_000_000, time.UTC)
	mustExec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	mustExec(`INSERT INTO groups (id, name, hwid_device_limit, routing_preset, updated_at) VALUES ($1, $2, 3, 'ru-direct', now())`, squadID, "snap-"+hexOf(3))
	mustExec(`INSERT INTO users (id, short_id, username, status, expire_at, traffic_limit_bytes, traffic_limit_strategy,
		subscription_token, hysteria_password, amneziawg_private_key, amneziawg_public_key, naive_password, xray_uuid,
		enabled_protocols, hwid_device_limit, updated_at)
		VALUES ($1, $2, $3, 'active', $4, 10737418240, 'monthly', $5, 'hp', 'awg-priv', 'awg-pub', 'np', $6, '["xray","hysteria"]', 0, now())`,
		liveID, hexOf(4), "snap-"+hexOf(4), expire, token, xray)
	mustExec(`INSERT INTO users (id, short_id, username, subscription_token, hysteria_password, amneziawg_private_key,
		amneziawg_public_key, naive_password, xray_uuid, updated_at, deleted_at)
		VALUES ($1, $2, $3, $4, 'x', 'x', 'x', 'x', $5, now(), now())`, deletedID, hexOf(4), "snap-"+hexOf(4), "tok-"+hexOf(16), uuid.NewString())
	mustExec(`INSERT INTO user_traffic(user_id,used_traffic_bytes) VALUES($1,9007199254740993) ON CONFLICT(user_id) DO UPDATE SET used_traffic_bytes=EXCLUDED.used_traffic_bytes`, liveID)
	mustExec(`INSERT INTO group_members (group_id, user_id) VALUES ($1, $2)`, squadID, liveID)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM group_members WHERE group_id = $1`, squadID)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{liveID, deletedID})
		_, _ = pool.Exec(bg, `DELETE FROM groups WHERE id = $1`, squadID)
	})

	records, err := users.NewReader(pool).SnapshotUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, u := range records {
		if u.ID == deletedID {
			t.Fatal("a deleted user is in the snapshot")
		}
		if u.ID != liveID {
			continue
		}
		found = true
		if u.TokenSHA256 != users.TokenSHA256(token) || u.Status != "active" || u.ExpireAt == nil || !u.ExpireAt.Equal(expire) ||
			u.TrafficUsedBytes == nil || *u.TrafficUsedBytes != 9007199254740993 ||
			u.TrafficLimitBytes == nil || *u.TrafficLimitBytes != 10737418240 || u.TrafficLimitStrategy != "monthly" ||
			u.HwidDeviceLimit == nil || *u.HwidDeviceLimit != 0 || u.RevokedAt != nil || u.RoutingPreset != nil ||
			!slices.Equal(u.EnabledProtocols, []string{"xray", "hysteria"}) || !slices.Equal(u.SquadIDs, []string{squadID}) ||
			u.Credentials.XrayUUID != xray || u.Credentials.HysteriaPassword != "hp" || u.Credentials.NaivePassword != "np" ||
			u.Credentials.AmneziawgPrivateKey != "awg-priv" || u.Credentials.AmneziawgPublicKey != "awg-pub" {
			t.Fatalf("%+v", u)
		}
	}
	if !found {
		t.Fatal("the live user is not in the snapshot")
	}
	if !slices.IsSortedFunc(records, func(a, b contract.UserRecord) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	}) {
		t.Fatal("not ordered by id: two builds of the same data would differ")
	}

	sq, err := squads.NewReader(pool).SnapshotSquads(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(sq, func(s contract.SquadRecord) bool { return s.ID == squadID })
	if i < 0 || sq[i].HostGrant == nil || sq[i].HostGrant.ProfileIDs == nil || sq[i].HostGrant.HostIDs == nil ||
		len(sq[i].HostGrant.ProfileIDs) != 0 || len(sq[i].HostGrant.HostIDs) != 0 || sq[i].HwidDeviceLimit == nil || *sq[i].HwidDeviceLimit != 3 || sq[i].RoutingPreset == nil || *sq[i].RoutingPreset != "ru-direct" {
		t.Fatalf("%+v", sq)
	}
}
