package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestNativeProfileHistoryScopes(t *testing.T) {
	dsn := os.Getenv("ICESLAB_PROFILE_HISTORY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires dedicated profilehistory_test database")
	}
	addr, e := url.Parse(dsn)
	if e != nil || addr.Hostname() != "127.0.0.1" || addr.Path != "/profilehistory_test" {
		t.Fatal("dedicated loopback profilehistory_test database required")
	}
	ctx := t.Context()
	pool, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("open fixture pool")
	}
	t.Cleanup(pool.Close)
	profile := uuid.NewString()
	if _, e = pool.Exec(ctx, "INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')", profile, "History fixture "+profile[:10]); e != nil {
		t.Fatal("seed fixture profile")
	}
	var ids []uuid.UUID
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, e := pool.Exec(c, "DELETE FROM api_tokens WHERE id=ANY($1::uuid[])", ids); e != nil {
			t.Error("remove fixture tokens")
		}
		if _, e := pool.Exec(c, "DELETE FROM profiles WHERE id=$1", profile); e != nil {
			t.Error("remove fixture profile")
		}
	})
	token := func(scopes string, ops any) string {
		t.Helper()
		id := uuid.New()
		v := "icp_" + uuid.NewString()
		h := sha256.Sum256([]byte(v))
		if _, e := pool.Exec(ctx, "INSERT INTO api_tokens(id,name,token_hash,scopes,operations) VALUES($1,'Profile history fixture',$2,$3::jsonb,$4::jsonb)", id, hex.EncodeToString(h[:]), scopes, ops); e != nil {
			t.Fatal("seed fixture token")
		}
		ids = append(ids, id)
		return v
	}
	reader := token(`["profiles:read"]`, nil)
	writer := token(`["profiles:write"]`, nil)
	monitor := token(`["monitor:read"]`, nil)
	selected := token(`["*"]`, `["GET /api/profiles/:id/revisions"]`)
	request := startHistoryFixture(t, dsn, settings.Notifications{})
	status := func(path, key string) int { n, _ := request("GET", path, key, ""); return n }

	for _, p := range []string{"/api/profiles/" + profile + "/revisions", "/api/profiles/" + profile + "/revisions/1/diff"} {
		for _, v := range []struct {
			k string
			n int
		}{{"", 401}, {reader, 200}, {writer, 403}, {monitor, 403}, {selected, 403}} {
			if got := status(p, v.k); got != v.n {
				t.Errorf("scope test %s: got %d expected %d", p, got, v.n)
			}
		}
	}
}

func startHistoryFixture(t *testing.T, dsn string, notify settings.Notifications) func(string, string, string, string) (int, []byte) {
	t.Helper()
	ctx := t.Context()
	cache := miniredis.RunT(t)
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal("open loopback")
	}
	host := ln.Addr().String()
	if e = ln.Close(); e != nil {
		t.Fatal("release port")
	}
	origin := "http://" + host
	values := map[string]string{"ICESLAB_STAND_LISTEN": host, "ICESLAB_STAND_DATABASE_URL": dsn, "ICESLAB_STAND_REDIS_URL": "redis://" + cache.Addr(), "ICESLAB_STAND_PUBLIC_URL": origin, "ICESLAB_STAND_NODE_ENV": "test", "ICESLAB_STAND_JWT_SECRET": uuid.NewString()}
	cfg, e := settings.APIStandFromEnv(func(k string) (string, bool) { v, ok := values[k]; return v, ok })
	if e != nil {
		t.Fatal("fixture settings", e)
	}
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- app.RunAPIStand(run, cfg, notify, "profile-history-test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Error("stand did not stop")
		}
	})
	client := http.Client{Timeout: 3 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	status := func(method, path, key, body string) (int, []byte) {
		req, e := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
		if e != nil {
			t.Fatal("request setup")
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		res, e := client.Do(req)
		if e != nil {
			return 0, nil
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		return res.StatusCode, b
	}
	until := time.Now().Add(35 * time.Second)
	for {
		if n, _ := status("GET", "/-/live", "", ""); n == 200 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("stand did not start")
		}
		select {
		case <-done:
			done <- fmt.Errorf("stopped")
			t.Fatal("fixture stand failed")
		default:
		}
		time.Sleep(time.Millisecond * 100)
	}
	return status
}
