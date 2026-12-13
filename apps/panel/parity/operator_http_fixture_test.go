package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type nativeOperator struct {
	origin  string
	cleanup func(func())
	ctx     context.Context
	pool    *pgxpool.Pool
	admin   uuid.UUID
	token   func(string, any) string
	exec    func(string, ...any)
	call    func(string, string, string, string) (int, map[string]any)
}

func withNativeOperator(t *testing.T, run func(nativeOperator)) {
	withNativeOperatorPeers(t, "", run)
}

func withNativeOperatorPeers(t *testing.T, peers string, run func(nativeOperator)) {
	dsn := os.Getenv("ICESLAB_NODE_POLICY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated iceslab_node_policy_test database")
	}
	u, e := url.Parse(dsn)
	if e != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_node_policy_test" || u.RawQuery != "" {
		t.Fatal("dedicated loopback fixture required")
	}
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "panel-backend", "prisma", "migrations")), log); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	admin := uuid.New()
	exec("INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'fixture',now())", admin, "fixture-"+admin.String())
	defer func() {
		_, _ = pool.Exec(ctx, "DELETE FROM api_tokens WHERE created_by_admin_id=$1", admin)
		_, _ = pool.Exec(ctx, "DELETE FROM admin_users WHERE id=$1", admin)
	}()
	token := func(scopes string, ops any) string {
		id, key := uuid.New(), "icp_"+uuid.NewString()
		sum := sha256.Sum256([]byte(key))
		exec("INSERT INTO api_tokens(id,name,token_hash,scopes,operations,created_by_admin_id) VALUES($1,'fixture',$2,$3::jsonb,$4::jsonb,$5)", id, hex.EncodeToString(sum[:]), scopes, ops, admin)
		return key
	}
	cache := miniredis.RunT(t)
	s, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := s.Addr().String()
	_ = s.Close()
	origin := "http://" + addr
	env := map[string]string{"ICESLAB_STAND_LISTEN": addr, "ICESLAB_STAND_DATABASE_URL": dsn, "ICESLAB_STAND_REDIS_URL": "redis://" + cache.Addr(), "ICESLAB_STAND_JWT_SECRET": uuid.NewString(), "ICESLAB_STAND_PUBLIC_URL": origin, "ICESLAB_STAND_NODE_ENV": "test"}
	env["ICESLAB_STAND_PROFILE_CONNECT_PEERS"] = peers
	cfg, err := settings.APIStandFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal("invalid stand fixture config")
	}
	runner, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- app.RunAPIStand(runner, cfg, settings.Notifications{}, "operator-test", log) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("stand did not stop")
		}
	}()
	client := &http.Client{Timeout: 3 * time.Second}
	call := func(method, path, key, body string) (int, map[string]any) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		res, err := client.Do(r)
		if err != nil {
			return 0, nil
		}
		defer func() { _ = res.Body.Close() }()
		var v map[string]any
		_ = json.NewDecoder(res.Body).Decode(&v)
		return res.StatusCode, v
	}
	for {
		if code, _ := call("GET", "/-/live", "", ""); code == 200 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("stand did not start")
		case <-time.After(50 * time.Millisecond):
		}
	}
	var clean []func()
	defer func() {
		for i := len(clean) - 1; i >= 0; i-- {
			clean[i]()
		}
	}()
	run(nativeOperator{origin: origin, cleanup: func(fn func()) { clean = append(clean, fn) }, ctx: ctx, pool: pool, admin: admin, token: token, exec: exec, call: call})
}
