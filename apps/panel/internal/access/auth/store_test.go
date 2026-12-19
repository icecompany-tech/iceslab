package auth_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
)

// A database with the old backend's tables: CI runs prisma migrate deploy on it.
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

func newRow(t *testing.T) string {
	t.Helper()
	blob := make([]byte, 16)
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(blob)
}

func TestTheStoreReadsTheOldTables(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	m := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	s := auth.NewDBStore(pool, client)

	admin := uuid.NewString()
	username := "c0-" + newRow(t)
	if _, err := pool.Exec(ctx, `INSERT INTO admin_users (id, username, password_hash, updated_at) VALUES ($1, $2, 'x', now())`, admin, username); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM api_tokens WHERE created_by_admin_id = $1`, admin)
		_, _ = pool.Exec(context.Background(), `DELETE FROM admin_users WHERE id = $1`, admin)
	})

	got, found, err := s.AdminByID(ctx, admin)
	if err != nil || !found || got.ID != admin || got.Role == "" || got.Deleted {
		t.Fatalf("%+v %v %v", got, found, err)
	}
	if _, found, err := s.AdminByID(ctx, uuid.NewString()); err != nil || found {
		t.Fatalf("unknown admin: %v %v", found, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE admin_users SET deleted_at = now() WHERE id = $1`, admin); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.AdminByID(ctx, admin); err != nil || !got.Deleted {
		t.Fatalf("%+v %v", got, err)
	}

	hash := newRow(t) + newRow(t)
	token := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO api_tokens (id, name, token_hash, scopes, created_by_admin_id) VALUES ($1, 'bot', $2, '["users:read"]', $3)`, token, hash, admin); err != nil {
		t.Fatal(err)
	}
	row, found, err := s.TokenByHash(ctx, hash)
	if err != nil || !found || row.ID != token || row.Name != "bot" || row.AdminID != admin || row.HasLast {
		t.Fatalf("%+v %v %v", row, found, err)
	}
	if len(row.Scopes) != 1 || row.Scopes[0] != "users:read" {
		t.Fatalf("scopes %v", row.Scopes)
	}
	if row.Operations != nil {
		t.Fatalf("SQL NULL selection: got %#v", row.Operations)
	}
	for _, tc := range []struct {
		value string
		want  []string
	}{
		{`[]`, []string{}},
		{`["GET /api/regions"]`, []string{"GET /api/regions"}},
		{`["GET /api/regions", null]`, []string{}},
		{`["GET /api/regions", 1]`, []string{}},
	} {
		if _, err := pool.Exec(ctx, `UPDATE api_tokens SET operations = $2::jsonb WHERE id = $1`, token, tc.value); err != nil {
			t.Fatal(err)
		}
		actual, found, err := s.TokenByHash(ctx, hash)
		if err != nil || !found || actual.Operations == nil || !slices.Equal(actual.Operations, tc.want) {
			t.Fatalf("selection %s: got %#v, found=%v, err=%v", tc.value, actual.Operations, found, err)
		}
	}
	if _, found, err := s.TokenByHash(ctx, "nothing"); err != nil || found {
		t.Fatalf("unknown token: %v %v", found, err)
	}
	at := time.Now().Truncate(time.Millisecond)
	if err := s.TouchToken(ctx, token, at); err != nil {
		t.Fatal(err)
	}
	row, _, err = s.TokenByHash(ctx, hash)
	if err != nil || !row.HasLast || !row.LastUsed.Equal(at) {
		t.Fatalf("%+v %v", row, err)
	}
}

func TestSessionStateReadsTheOldKeys(t *testing.T) {
	m := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	s := auth.NewDBStore(nil, client)
	ctx := context.Background()

	state := func(jti string, issued float64) auth.SessionState {
		t.Helper()
		got, err := s.SessionState(ctx, jti, adminA, issued)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if state("j1", 1000) != auth.SessionLive {
		t.Fatal("no keys")
	}
	if err := m.Set("auth:revoked:j2", "1"); err != nil {
		t.Fatal(err)
	}
	if state("j2", 1000) != auth.SessionSignedOut {
		t.Fatal("revoked")
	}
	if err := m.Set("auth:sessions-ended:"+adminA, "1000"); err != nil {
		t.Fatal(err)
	}
	if state("j1", 1000) != auth.SessionEnded {
		t.Fatal("issued at the very moment counts as ended")
	}
	if state("j1", 999) != auth.SessionEnded {
		t.Fatal("issued before")
	}
	if state("j1", 1001) != auth.SessionLive {
		t.Fatal("issued after")
	}
	m.Close()
	if _, err := s.SessionState(ctx, "j1", adminA, 1000); err == nil {
		t.Fatal("Redis away is an error, the check answers 503")
	}
}
