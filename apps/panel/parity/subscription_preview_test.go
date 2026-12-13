package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func TestNativeSubscriptionPreviewScopes(t *testing.T) {
	dsn := os.Getenv("ICESLAB_PREVIEW_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated ICESLAB_PREVIEW_TEST_DATABASE_URL")
	}
	database, err := url.Parse(dsn)
	if err != nil || database.Hostname() != "127.0.0.1" || database.Path != "/iceslab_preview_test" || database.RawQuery != "" {
		t.Fatal("expected dedicated iceslab_preview_test database on IPv4 loopback")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("open dedicated fixture")
	}
	t.Cleanup(pool.Close)
	store := miniredis.RunT(t)
	id, password := uuid.NewString(), uuid.NewString()
	username := "preview-operator-" + id[:8]
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal("hash fixture password")
	}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal("seed preview authorization fixtures")
		}
	}
	run("INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,$3,now())", id, username, string(hash))
	var tokenIDs []string
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, tokenID := range tokenIDs {
			_, _ = pool.Exec(ctx, "DELETE FROM api_tokens WHERE id=$1", tokenID)
		}
		_, _ = pool.Exec(ctx, "DELETE FROM admin_audit_events WHERE actor_id=$1", id)
		_, _ = pool.Exec(ctx, "DELETE FROM admin_users WHERE id=$1", id)
	})
	token := func(scopes string, operations any) string {
		t.Helper()
		tokenID, value := uuid.NewString(), "icp_"+uuid.NewString()
		sum := sha256.Sum256([]byte(value))
		run("INSERT INTO api_tokens(id,name,token_hash,scopes,operations,created_by_admin_id) VALUES($1,$2,$3,$4::jsonb,$5::jsonb,$6)",
			tokenID, "Synthetic preview permission", hex.EncodeToString(sum[:]), scopes, operations, id)
		tokenIDs = append(tokenIDs, tokenID)
		return value
	}
	reader := token(`["settings:read"]`, nil)
	writer := token(`["settings:write"]`, nil)
	monitor := token(`["monitor:read"]`, nil)
	selected := token(`["*"]`, `["GET /api/settings/subscription/preview-url"]`)

	socket, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("reserve loopback port")
	}
	address := socket.Addr().String()
	if err := socket.Close(); err != nil {
		t.Fatal("release loopback port")
	}
	origin := "http://" + address
	config := map[string]string{
		"ICESLAB_STAND_LISTEN": address, "ICESLAB_STAND_DATABASE_URL": dsn, "ICESLAB_STAND_REDIS_URL": "redis://" + store.Addr(),
		"ICESLAB_STAND_JWT_SECRET": uuid.NewString(), "ICESLAB_STAND_PUBLIC_URL": origin, "ICESLAB_STAND_NODE_ENV": "test",
		"ICESLAB_STAND_SUBSCRIPTION_PUBLIC_URL": "https://subscription.example.test", "ICESLAB_STAND_SUBSCRIPTION_PATH_PREFIX": "/connect",
	}
	cfg, err := settings.APIStandFromEnv(func(name string) (string, bool) { value, ok := config[name]; return value, ok })
	if err != nil {
		t.Fatal("load native stand fixture config")
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	var serveErr error
	go func() {
		defer close(stopped)
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		serveErr = app.RunAPIStand(ctx, cfg, settings.Notifications{}, "preview-test", logger)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(7 * time.Second):
			t.Error("native loopback stand did not stop")
		}
	})

	public := &http.Client{Timeout: 4 * time.Second}
	t.Cleanup(public.CloseIdleConnections)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal("create fixture session jar")
	}
	operator := &http.Client{Timeout: 4 * time.Second, Jar: jar}
	t.Cleanup(operator.CloseIdleConnections)
	call := func(client *http.Client, method, path, bearer, body string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal("prepare preview request")
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, nil, ""
		}
		defer func() { _ = res.Body.Close() }()
		value, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal("read native preview response")
		}
		return res.StatusCode, res.Header, string(value)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		if status, _, _ := call(public, "GET", "/-/live", "", ""); status == 200 {
			break
		}
		select {
		case <-stopped:
			t.Fatalf("native loopback stand exited (error present: %v)", serveErr != nil)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("native loopback stand never became live")
		}
		time.Sleep(100 * time.Millisecond)
	}
	const previewPath = "/api/settings/subscription/preview-url"
	for _, tc := range []struct {
		method, bearer, body string
		want                 int
	}{
		{"GET", "", "", 401}, {"POST", "", `{}`, 401},
		{"GET", reader, "", 200}, {"POST", reader, `{}`, 403},
		{"GET", writer, "", 403}, {"POST", writer, `{}`, 200},
		{"GET", monitor, "", 403}, {"GET", selected, "", 403},
	} {
		status, _, _ := call(public, tc.method, previewPath, tc.bearer, tc.body)
		if status != tc.want {
			t.Errorf("%s preview with tested scope: HTTP %d, want %d", tc.method, status, tc.want)
		}
	}
	credentials, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		t.Fatal("encode fixture login")
	}
	if status, _, _ := call(operator, "POST", "/api/auth/login", "", string(credentials)); status != 200 {
		t.Fatalf("native sign-in: HTTP %d", status)
	}
	status, headers, reply := call(operator, "POST", previewPath, "",
		`{"state":"expired","lang":"en","draft":{"subscriptionDeadTexts":{"expired":{"en":"Draft text for loopback"}}}}`)
	if status != 200 || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("issue native preview: HTTP %d", status)
	}
	var ticket struct {
		URL              string
		ExpiresInSeconds int
	}
	if json.Unmarshal([]byte(reply), &ticket) != nil || ticket.ExpiresInSeconds != 900 {
		t.Fatal("wrong preview ticket response")
	}
	link, err := url.Parse(ticket.URL)
	if err != nil || link.Scheme+"://"+link.Host != origin || link.RawQuery != "lang=en" {
		t.Fatal("native preview used the wrong panel origin")
	}
	status, headers, html := call(public, "GET", link.RequestURI(), "", "")
	if status != 200 || headers.Get("Cache-Control") != "no-store" || headers.Get("Referrer-Policy") != "no-referrer" ||
		headers.Get("Content-Type") != "text/html; charset=utf-8" || !strings.Contains(html, "Draft text for loopback") ||
		!strings.Contains(html, "https://subscription.example.test/connect/preview-token") {
		t.Fatalf("public preview did not render the synthetic draft and split origin: HTTP %d", status)
	}
	// Already-issued legacy core-file URLs must fail closed without exposing
	// either path credential. Keep this probe synthetic; no installer material
	// is needed to prove the native API's 410 contract.
	legacySHA, legacyToken := strings.Repeat("a", 64), "fixture-token"
	status, headers, body := call(public, "GET", "/api/internal/core-files/"+legacySHA+"/"+legacyToken, "", "")
	if status != 410 || headers.Get("Cache-Control") != "no-store" ||
		!strings.Contains(body, `"error":"FRESH_INSTALL_DATA_REQUIRED"`) ||
		strings.Contains(body, legacySHA) || strings.Contains(body, legacyToken) {
		t.Fatalf("legacy core-file URL did not fail closed: HTTP %d", status)
	}
	assertNativeHeartbeat(t, pool, public, origin, store)
	store.FastForward(900 * time.Second)
	status, headers, _ = call(public, "GET", link.RequestURI(), "", "")
	if status != 404 || headers.Get("Cache-Control") != "no-store" || headers.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("expired native ticket replied HTTP %d", status)
	}
}
