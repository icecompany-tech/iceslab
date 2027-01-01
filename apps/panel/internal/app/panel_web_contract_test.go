package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func checkPanelWebDecoders(t *testing.T, backend string, payloads map[string]map[string]json.RawMessage) {
	t.Helper()
	helper, err := filepath.Abs("panel_web_decode.mjs")
	if err != nil {
		t.Fatal("resolve panel-web decoder helper")
	}
	input, err := json.Marshal(payloads)
	if err != nil {
		t.Fatal("encode synthetic replies for the panel-web parsers")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--import", "tsx", helper)
	cmd.Dir = backend
	cmd.Env = append(os.Environ(), "TSX_TSCONFIG_PATH="+filepath.Join(backend, "..", "panel-web", "tsconfig.app.json"))
	cmd.Stdin = bytes.NewReader(input)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("panel-web decoder check failed: %s", strings.TrimSpace(string(output)))
	}
	t.Logf("panel-web decoders accepted %d native JSON responses", len(payloads))
}

type panelWebRoute struct{ Method, Path string }

// Compare methods and path shapes. A renamed parameter does not change a URL.
// Body and authorization checks are exercised by the native HTTP fixtures.
func checkOperatorInventory(t *testing.T, routes []panelWebRoute, stand http.Handler) {
	t.Helper()
	raw, err := OperatorOpenAPI("dev")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`\{[^/{}]+\}`)
	seen := make(map[string]string)
	for path, item := range doc.Paths {
		if !strings.HasPrefix(path, "/api/") {
			continue
		}
		for method, data := range item {
			switch method {
			case "get", "post", "put", "patch", "delete":
			default:
				continue
			}
			var op struct {
				ID string `json:"operationId"`
			}
			if err := json.Unmarshal(data, &op); err != nil || op.ID == "" {
				t.Fatalf("missing operationId on %s %s", method, path)
			}
			key := strings.ToUpper(method) + " " + param.ReplaceAllString(path, "{}")
			if prev, ok := seen[key]; ok {
				t.Fatalf("ambiguous operation %s: %s and %s", key, prev, op.ID)
			}
			seen[key] = op.ID
		}
	}
	total := len(seen)
	for _, route := range routes {
		if !strings.HasPrefix(route.Path, "/api/") {
			continue
		}
		key := route.Method + " " + panelWebRouteParameter.ReplaceAllString(route.Path, "{}")
		if _, ok := seen[key]; !ok {
			t.Errorf("Fastify operation missing from operator OpenAPI: %s", key)
		}
		delete(seen, key)
	}
	// These operations shipped only in Go. Pin each method, route shape and
	// operationId independently of the generated OpenAPI document. Probe the
	// real native handler before rejecting any remaining unmatched operation.
	probe := strings.NewReplacer(
		"{id}", "00000000-0000-0000-0000-000000000001",
		"{addressId}", "00000000-0000-0000-0000-000000000002",
		"{reservationId}", "00000000-0000-0000-0000-000000000003",
		"{check}", "e4.country.v1",
	)
	for _, route := range []struct{ method, path, operation string }{
		{http.MethodPost, "/api/hosts/bulk/preview", "previewBulkHosts"},
		{http.MethodPost, "/api/hosts/bulk", "createBulkHosts"},
		{http.MethodGet, "/api/nodes/{id}/address-inventory", "getNodeAddressInventory"},
		{http.MethodPut, "/api/nodes/{id}/address-inventory/{addressId}/expectation", "setNodeAddressExpectation"},
		{http.MethodGet, "/api/nodes/{id}/addresses/{addressId}/checks/{check}", "getIPCheckVersions"},
		{http.MethodPut, "/api/nodes/{id}/addresses/{addressId}/checks/{check}", "putIPCheckVersion"},
		{http.MethodGet, "/api/product-access", "getProductAccess"},
		{http.MethodGet, "/api/product-access/availability", "getProductAccessAvailability"},
		{http.MethodGet, "/api/product-access/dedicated-nodes/{id}/preview", "getDedicatedNodePreview"},
		{http.MethodPut, "/api/product-access/products/{id}", "putProductAccessProduct"},
		{http.MethodPut, "/api/product-access/assignments/{id}", "putProductAccessAssignment"},
		{http.MethodPut, "/api/product-access/assignments/{id}/personal-source", "putProductPersonalSource"},
		{http.MethodGet, "/api/product-access/assignments/{id}/dedicated-node", "getDedicatedAssignment"},
		{http.MethodPut, "/api/product-access/assignments/{id}/dedicated-node", "putDedicatedAssignment"},
		{http.MethodGet, "/api/product-access/products/{id}/shared-pool", "getProductSharedPool"},
		{http.MethodGet, "/api/product-access/products/{id}/shared-pool/availability", "getProductSharedPoolAvailability"},
		{http.MethodPut, "/api/product-access/products/{id}/shared-pool", "putProductSharedPool"},
		{http.MethodPost, "/api/product-access/products/{id}/shared-pool/recovery", "recoverSharedPool"},
		{http.MethodPost, "/api/cascades/{id}/regional-pool", "changeRegionalPool"},
		{http.MethodGet, "/api/product-access/awg-devices/{id}/exit", "getAWGPeerGrant"},
		{http.MethodPut, "/api/product-access/awg-devices/{id}/exit", "putAWGPeerGrant"},
		{http.MethodGet, "/api/product-access/awg-devices/{id}/ports/{reservationId}", "getAWGPortReservation"},
		{http.MethodPut, "/api/product-access/awg-devices/{id}/ports/{reservationId}", "putAWGPortReservation"},
		{http.MethodGet, "/api/product-access/native-gre-pairs/{id}", "getNativeGREPair"},
		{http.MethodPut, "/api/product-access/native-gre-pairs/{id}", "putNativeGREPair"},
	} {
		key := route.method + " " + param.ReplaceAllString(route.path, "{}")
		if got := seen[key]; got != route.operation {
			t.Errorf("expected Go-only %s with operationId %q, got %q", key, route.operation, got)
		}
		delete(seen, key)
		path := probe.Replace(route.path)
		reply := httptest.NewRecorder()
		stand.ServeHTTP(reply, httptest.NewRequest(route.method, path, nil))
		if reply.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: got %d, want 401", key, reply.Code)
		}
	}
	for key := range seen {
		t.Errorf("operator operation absent from Fastify inventory: %s", key)
	}
	t.Logf("compared %d operator OpenAPI operations", total)
}

// Fastify printRoutes groups different names for a single dynamic segment
// (e.g. :id|:userId). Substitute the whole segment once, including in probes.
var panelWebRouteParameter = regexp.MustCompile(`:[a-zA-Z_][a-zA-Z_0-9]*(?:\|:[a-zA-Z_][a-zA-Z_0-9]*)*`)

func TestPanelWebRouteParameter(t *testing.T) {
	path := "/api/nodes/:id|:nodeId/core-recipe-selections/:engine"
	if got := panelWebRouteParameter.ReplaceAllString(path, "fixture"); got != "/api/nodes/fixture/core-recipe-selections/fixture" {
		t.Fatalf("incorrect probe URL: %s", got)
	}
}

func checkPanelWebFirstOpening(t *testing.T, origin string, client *http.Client, backend, username, password, admin string) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal("create empty browser cookie jar")
	}
	browser := *client
	browser.Jar = jar
	visit := func(client *http.Client, method, path string, input map[string]string, cookie *http.Cookie) (int, map[string]json.RawMessage, []*http.Cookie) {
		t.Helper()
		var body io.Reader
		if input != nil {
			data, err := json.Marshal(input)
			if err != nil {
				t.Fatal("encode fixture login")
			}
			body = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, origin+path, body)
		if err != nil {
			t.Fatalf("prepare %s %s", method, path)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("call %s %s", method, path)
		}
		defer func() { _ = res.Body.Close() }()
		var result map[string]json.RawMessage
		_ = json.NewDecoder(res.Body).Decode(&result) // 204 and router-level 404 have no JSON.
		return res.StatusCode, result, res.Cookies()
	}
	status, authStatus, _ := visit(&browser, "GET", "/api/auth/status", nil, nil)
	var registration map[string]bool
	var publicPanel map[string]string
	if status != 200 || json.Unmarshal(authStatus["registration"], &registration) != nil ||
		json.Unmarshal(authStatus["panel"], &publicPanel) != nil || registration["enabled"] ||
		publicPanel["publicUrl"] != "http://127.0.0.1" || publicPanel["subscriptionPathPrefix"] != "/sub" {
		t.Fatalf("GET /api/auth/status did not provide panel fields for an initialized operator: HTTP %d", status)
	}
	if status, _, _ := visit(&browser, "GET", "/api/auth/me", nil, nil); status != 401 {
		t.Errorf("empty cookie jar must be refused: HTTP %d", status)
	}
	if status, reply, _ := visit(&browser, "POST", "/api/auth/login", map[string]string{"username": username, "password": "wrong-fixture-password"}, nil); status != 401 || string(reply["error"]) != `"INVALID_CREDENTIALS"` {
		t.Errorf("invalid password refusal: HTTP %d", status)
	}
	status, login, cookies := visit(&browser, "POST", "/api/auth/login", map[string]string{"username": username, "password": password}, nil)
	if status != 200 {
		t.Fatalf("fixture password sign-in: HTTP %d", status)
	}
	var loginAdmin map[string]json.RawMessage
	if json.Unmarshal(login["admin"], &loginAdmin) != nil || string(loginAdmin["id"]) != strconv.Quote(admin) {
		t.Fatal("sign-in did not return the current operator")
	}
	var activeCookie *http.Cookie
	for _, cookie := range cookies {
		if cookie.Name == "iceslab_auth" && cookie.HttpOnly && cookie.Path == "/" && cookie.SameSite == http.SameSiteStrictMode {
			activeCookie = cookie
		}
	}
	if activeCookie == nil || activeCookie.Value == "" {
		t.Fatal("sign-in did not issue the session cookie")
	}
	status, me, _ := visit(&browser, "GET", "/api/auth/me", nil, nil)
	if status != 200 || string(me["id"]) != strconv.Quote(admin) {
		t.Fatalf("new authenticated read with cookie only: HTTP %d", status)
	}
	payloads := map[string]map[string]json.RawMessage{"login": loginAdmin, "session": me}
	status, payload, _ := visit(&browser, "GET", "/health", nil, nil)
	if status != 200 || string(payload["status"]) != `"ok"` || string(payload["db"]) != `"ok"` || string(payload["redis"]) != `"ok"` {
		t.Fatalf("health did not report both local dependencies ready: HTTP %d", status)
	}
	for _, endpoint := range []struct{ name, path string }{
		{"overview", "/api/dashboard/overview"},
		{"traffic-1h", "/api/dashboard/traffic-series?period=1h"},
		{"traffic-7d", "/api/dashboard/traffic-series?period=7d"},
		{"traffic-30d", "/api/dashboard/traffic-series?period=30d"},
		{"traffic-90d", "/api/dashboard/traffic-series?period=90d"},
		{"brand", "/api/settings/public"},
	} {
		status, body, _ := visit(&browser, "GET", endpoint.path, nil, nil)
		t.Logf("first opening GET %s → %d", endpoint.path, status)
		if status == 200 {
			payloads[endpoint.name] = body
		} else if status != 404 && status != 405 || os.Getenv("ICESLAB_FRONT_CONTRACT_REQUIRE_STARTUP") == "1" {
			t.Errorf("first opening GET %s failed: HTTP %d", endpoint.path, status)
		}
	}
	checkPanelWebDecoders(t, backend, payloads)
	status, _, cleared := visit(&browser, "POST", "/api/auth/logout", nil, nil)
	if status != 204 {
		t.Fatalf("sign-out did not return 204: HTTP %d", status)
	}
	clearedSession := false
	for _, cookie := range cleared {
		if cookie.Name == "iceslab_auth" && cookie.MaxAge < 0 {
			clearedSession = true
		}
	}
	if !clearedSession {
		t.Error("sign-out did not clear the session cookie")
	}
	if status, _, _ := visit(&browser, "GET", "/api/auth/me", nil, nil); status != 401 {
		t.Errorf("new read after sign-out with empty jar: HTTP %d", status)
	}
	if status, _, _ := visit(client, "GET", "/api/auth/me", nil, activeCookie); status != 401 {
		t.Errorf("old session replay after sign-out: HTTP %d", status)
	}
}

func panelWebBinary(t *testing.T, binary, dsn, redisAddress, secret, nodeEnv string) string {
	t.Helper()
	if !filepath.IsAbs(binary) {
		t.Fatal("expected an absolute standalone binary path")
	}
	socket, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("allocate loopback address for binary")
	}
	address := socket.Addr().String()
	if err := socket.Close(); err != nil {
		t.Fatal("release loopback address")
	}
	cmd := exec.CommandContext(t.Context(), binary, "api")
	cmd.Env = []string{"ICESLAB_STAND_LISTEN=" + address, "ICESLAB_STAND_DATABASE_URL=" + dsn,
		"ICESLAB_STAND_REDIS_URL=redis://" + redisAddress, "ICESLAB_STAND_JWT_SECRET=" + secret,
		"ICESLAB_STAND_PUBLIC_URL=http://127.0.0.1", "ICESLAB_STAND_NODE_ENV=" + nodeEnv, "ICESLAB_STAND_GITHUB_REPO=%"}
	for _, key := range []string{"SystemRoot", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "LOCALAPPDATA"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	if err := cmd.Start(); err != nil {
		t.Fatal("start standalone binary on loopback")
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	origin := "http://" + address
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, "GET", origin+"/-/live", nil)
		if err != nil {
			t.Fatal("prepare binary readiness probe")
		}
		if res, err := client.Do(req); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == 200 {
				return origin
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("standalone binary did not become live")
		case <-ticker.C:
		}
	}
}

func panelWebFastifyInventory(t *testing.T, backend, dsn, redisAddress, secret string) []panelWebRoute {
	t.Helper()
	helper, err := filepath.Abs("panel_web_routes.mjs")
	if err != nil {
		t.Fatal("resolve inventory helper")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--import", "tsx", helper)
	cmd.Dir = backend
	cmd.Env = []string{"DATABASE_URL=" + dsn, "REDIS_URL=redis://" + redisAddress, "JWT_SECRET=" + secret,
		"NODE_ENV=test", "LOG_LEVEL=fatal", "PUBLIC_URL=http://127.0.0.1"}
	for _, key := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "LOCALAPPDATA"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	bytes, err := cmd.Output()
	if err != nil {
		t.Fatal("Fastify registration inventory failed; check backend dependencies and the dedicated stores")
	}
	var inventory struct {
		Routes     []panelWebRoute
		Unverified []string
	}
	if json.Unmarshal(bytes, &inventory) != nil || len(inventory.Routes) == 0 {
		t.Fatal("Fastify inventory did not return a route list")
	}
	for _, route := range inventory.Unverified {
		if route == "GET /admin/queues/*" {
			t.Log("legacy Bull Board wildcard retained in the full inventory; outside panel-web API")
			continue
		}
		t.Errorf("Fastify could not resolve registration %s", route)
	}
	return inventory.Routes
}

func panelWebSession(t *testing.T, admin, secret string) string {
	t.Helper()
	now := time.Now()
	claims, err := json.Marshal(map[string]any{
		"sub": admin, "jti": uuid.NewString(), "iatMs": now.UnixMilli(), "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal("encode fixture session")
	}
	encode := base64.RawURLEncoding.EncodeToString
	token := encode([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + encode(claims)
	hash := hmac.New(sha256.New, []byte(secret))
	_, _ = hash.Write([]byte(token))
	return token + "." + encode(hash.Sum(nil))
}

func TestPanelWebNativeContract(t *testing.T) {
	dsn, backend := os.Getenv("ICESLAB_FRONT_CONTRACT_DSN"), os.Getenv("ICESLAB_BACKEND")
	if dsn == "" || backend == "" {
		t.Skip("requires migrated ICESLAB_FRONT_CONTRACT_DSN and absolute ICESLAB_BACKEND")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/iceslab_front_contract_test" || !filepath.IsAbs(backend) {
		t.Fatal("expected an isolated iceslab_front_contract_test database on IPv4 loopback and an absolute Fastify backend path")
	}
	ctx := t.Context()
	if err := schema.Up(ctx, dsn); err != nil {
		t.Fatal("apply Go stand migrations to the dedicated database")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open dedicated database")
	}
	t.Cleanup(pool.Close)
	r := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: r.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	admin, user, node, profile, binding, host, squad := uuid.NewString(), uuid.NewString(), uuid.NewString(),
		uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	secret := uuid.NewString()
	name := "front-" + user[:8]
	password := "test-password-" + uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal("hash synthetic operator password")
	}
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed dedicated fixture: %v", err)
		}
	}
	t.Cleanup(func() {
		for _, cleanup := range []struct{ table, key, id string }{
			{"admin_audit_events", "actor_id", admin},
			{"hosts", "id", host}, {"profile_node_bindings", "id", binding}, {"groups", "id", squad},
			{"profiles", "id", profile}, {"users", "id", user}, {"nodes", "id", node}, {"admin_users", "id", admin},
		} {
			if _, err := pool.Exec(context.Background(), "DELETE FROM "+cleanup.table+" WHERE "+cleanup.key+"=$1", cleanup.id); err != nil {
				t.Errorf("fixture cleanup failed for %s", cleanup.table)
			}
		}
	})
	run("INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,$3,now())", admin, name, string(hash))
	run(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,$2,$2,$2,'fixture-hy','fixture-wg','fixture-wg-public','fixture-naive',$1,now())`, user, name)
	now := time.Now().UTC()
	run("UPDATE users SET expire_at=$2 WHERE id=$1", user, now.Add(48*time.Hour))
	run("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,'192.0.2.10','unknown','test-fixture',now())", node, name)
	run(`INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{"subprotocol":"vless","securityLayer":"none"}')`, profile, name)
	run("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,443,'tcp')", binding, profile, node)
	run("INSERT INTO hosts(id,binding_id,remark,is_hidden,updated_at) VALUES($1,$2,$3,false,now())", host, binding, name)
	run("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", squad, name)
	run("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", squad, user)
	run("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", squad, profile)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	parts := Parts{Version: "fixture", Redis: redisClient, Client: clientip.New(0), Gates: gate.NewStore(redisClient), Logger: logger,
		Settings: settings.Settings{JWTSecret: []byte(secret), Snapshot: settings.SnapshotListener{HWIDMaxDevices: 1000}},
		Auth:     auth.NewVerifier([]byte(secret), auth.NewDBStore(pool, redisClient), kernel.SystemClock{}, nil)}
	writer, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
	if err != nil {
		t.Fatal("initialize native stand writes")
	}
	// A syntactically invalid GitHub path keeps the incidental release check offline.
	stand, err := newAPIStandHandler(parts, pool, nil, writer, settings.APIStand{Settings: parts.Settings, PublicOrigin: "http://127.0.0.1", GitHubRepo: "%"})
	if err != nil {
		t.Fatal("construct native API stand")
	}
	// httptest exercises the same handler as the api-stand role, with no UI server.
	server := httptest.NewServer(stand)
	t.Cleanup(server.Close)
	session := panelWebSession(t, admin, secret)
	call := func(t *testing.T, method, path, body string, signedIn bool) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("prepare %s %s", method, path)
		}
		if signedIn {
			req.AddCookie(&http.Cookie{Name: "iceslab_auth", Value: session})
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatalf("call %s %s", method, path)
		}
		defer func() { _ = res.Body.Close() }()
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatalf("read %s %s", method, path)
		}
		return res.StatusCode, string(raw)
	}
	decode := make(map[string]map[string]json.RawMessage)
	get := func(t *testing.T, path string) map[string]json.RawMessage {
		t.Helper()
		status, body := call(t, "GET", path, "", true)
		var payload map[string]json.RawMessage
		if status != 200 || json.Unmarshal([]byte(body), &payload) != nil || payload == nil {
			t.Fatalf("GET %s: want 200 JSON object, got HTTP %d", path, status)
		}
		switch {
		case strings.HasPrefix(path, "/api/users?page="):
			decode["users"] = payload
		case strings.HasSuffix(path, "/delivery"):
			decode["delivery"] = payload
		case strings.HasSuffix(path, "/endpoints"):
			decode["endpoints"] = payload
		case strings.HasPrefix(path, "/api/users/") && strings.HasSuffix(path, "/hwid-devices"):
			decode["devices"] = payload
		}
		return payload
	}
	requireKeys := func(t *testing.T, payload map[string]json.RawMessage, keys ...string) {
		t.Helper()
		for _, field := range keys {
			if _, ok := payload[field]; !ok {
				t.Errorf("missing JSON field %s", field)
			}
		}
	}
	assertList := func(t *testing.T, path, key, id string, fields ...string) {
		t.Helper()
		payload := get(t, path)
		var items []map[string]json.RawMessage
		if json.Unmarshal(payload[key], &items) != nil || items == nil {
			t.Fatalf("%s needs array %s", path, key)
		}
		for _, item := range items {
			if string(item["id"]) == strconv.Quote(id) {
				requireKeys(t, item, fields...)
				return
			}
		}
		t.Errorf("%s did not return synthetic record", path)
	}
	root := "/api/users/" + user
	t.Run("first opening with cookie", func(t *testing.T) {
		checkPanelWebFirstOpening(t, server.URL, server.Client(), backend, name, password, admin)
	})
	if binary := os.Getenv("ICESLAB_FRONT_CONTRACT_BINARY"); binary != "" {
		t.Run("shipped binary first opening", func(t *testing.T) {
			origin := panelWebBinary(t, binary, dsn, r.Addr(), secret, "test")
			client := &http.Client{Timeout: 10 * time.Second}
			t.Cleanup(client.CloseIdleConnections)
			checkPanelWebFirstOpening(t, origin, client, backend, name, password, admin)
		})
		t.Run("shipped binary production cookie", func(t *testing.T) {
			origin := panelWebBinary(t, binary, dsn, r.Addr(), secret, "production")
			input, err := json.Marshal(map[string]string{"username": name, "password": password})
			if err != nil {
				t.Fatal("encode fixture sign-in")
			}
			req, err := http.NewRequestWithContext(t.Context(), "POST", origin+"/api/auth/login", bytes.NewReader(input))
			if err != nil {
				t.Fatal("prepare fixture sign-in")
			}
			req.Header.Set("Content-Type", "application/json")
			client := &http.Client{Timeout: 10 * time.Second}
			t.Cleanup(client.CloseIdleConnections)
			res, err := client.Do(req)
			if err != nil {
				t.Fatal("call binary sign-in")
			}
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != 200 {
				t.Fatalf("production-mode fixture sign-in returned HTTP %d", res.StatusCode)
			}
			for _, cookie := range res.Cookies() {
				if cookie.Name == "iceslab_auth" && cookie.Secure && cookie.HttpOnly && cookie.Path == "/" && cookie.SameSite == http.SameSiteStrictMode {
					return
				}
			}
			t.Error("production binary omitted Secure session cookie attributes")
		})
	}
	t.Run("users and card", func(t *testing.T) {
		assertList(t, "/api/users?page=1&limit=25&sort=username&order=asc&search="+name, "users", user,
			"shortId", "username", "status", "expireAt", "trafficLimitBytes", "trafficUsedBytes", "lifetimeTrafficBytes", "trafficLimitStrategy",
			"lastTrafficResetAt", "lastOnlineAt", "firstConnectedAt", "lastConnectedNodeId", "lastConnectedNodeName", "subscriptionToken",
			"subRevokedAt", "hwidDeviceLimit", "description", "tag", "telegramId", "email", "groupIds", "createdAt")
		window := url.Values{
			"limit": {"1"}, "status": {"active"}, "search": {name},
			"expiresAfter": {now.Format(time.RFC3339Nano)}, "expiresBefore": {now.Add(168 * time.Hour).Format(time.RFC3339Nano)},
		}
		if string(get(t, "/api/users?"+window.Encode())["total"]) != "1" {
			t.Error("panel expiring-user shortcut did not count the seeded account in the next 168h")
		}
		requireKeys(t, get(t, "/api/users/tags"), "tags")
		requireKeys(t, get(t, root+"/delivery"), "routing")
		endpoints := get(t, root+"/endpoints")
		var offers []map[string]json.RawMessage
		if json.Unmarshal(endpoints["endpoints"], &offers) != nil || len(offers) != 1 {
			t.Fatal("card expected one actual endpoint built from the seeded binding")
		}
		requireKeys(t, offers[0], "protocol", "label", "nodeId", "host", "port", "uri")
		requireKeys(t, get(t, root+"/hwid-devices"), "devices")
	})
	t.Run("operator registries and cards", func(t *testing.T) {
		assertList(t, "/api/nodes?page=1&limit=100", "nodes", node, "name", "address", "status")
		assertList(t, "/api/profiles", "profiles", profile, "name", "protocol", "config")
		assertList(t, "/api/hosts?nodeId="+node, "hosts", host, "remark", "bindingId")
		assertList(t, "/api/bindings?nodeId="+node, "bindings", binding, "profileId", "nodeId", "port", "transport")
		assertList(t, "/api/squads", "squads", squad, "name", "profileIds")
		requireKeys(t, get(t, "/api/nodes/"+node), "id", "name", "address", "status")
		requireKeys(t, get(t, "/api/nodes/"+node+"/sync-status"), "applied", "online", "lastInboundSyncAt")
		requireKeys(t, get(t, "/api/profiles/"+profile), "id", "name", "protocol", "config")
		requireKeys(t, get(t, "/api/profiles/"+profile+"/host-fields"), "fields")
		requireKeys(t, get(t, "/api/profiles/"+profile+"/key-impact"), "hosts", "nodes", "bindings", "users", "configs")
		requireKeys(t, get(t, "/api/hosts/"+host), "id", "remark", "bindingId")
		requireKeys(t, get(t, "/api/squads/"+squad), "id", "name", "profileIds")
		requireKeys(t, get(t, "/api/cascades"), "cascades")
		requireKeys(t, get(t, "/api/node-policies"), "policies")
		requireKeys(t, get(t, "/api/route-policies"), "policies")
		requireKeys(t, get(t, "/api/regions"), "regions")
		requireKeys(t, get(t, "/api/hwid-devices"), "rows", "total", "users", "atLimit", "distribution")
		requireKeys(t, get(t, "/api/system/version"), "current", "latest", "updateAvailable", "releaseUrl", "stars", "checkedAt")
	})
	t.Run("write and reread", func(t *testing.T) {
		if status, _ := call(t, "PUT", root, `{"description":"front-contract-edit"}`, true); status != 200 {
			t.Fatalf("update from user card: HTTP %d", status)
		}
		after := get(t, root)
		if string(after["description"]) != `"front-contract-edit"` {
			t.Fatal("fresh card did not read the saved description")
		}
		decode["user"] = after
	})
	t.Run("panel-web JSON decoders", func(t *testing.T) {
		if len(decode) != 5 {
			t.Fatalf("expected five synthetic replies to decode, got %d", len(decode))
		}
		checkPanelWebDecoders(t, backend, decode)
	})
	t.Run("anonymous protected reads", func(t *testing.T) {
		for _, path := range []string{"/api/users", root + "/endpoints", "/api/nodes", "/api/system/version"} {
			if status, _ := call(t, "GET", path, "", false); status != 401 {
				t.Errorf("GET %s without cookie: got %d, want 401", path, status)
			}
		}
	})
	t.Run("Fastify registrations against standalone role", func(t *testing.T) {
		routes := panelWebFastifyInventory(t, backend, dsn, r.Addr(), secret)
		checkOperatorInventory(t, routes, stand)
		native, absent, other := 0, 0, 0
		apiNative, apiAbsent, apiOther := 0, 0, 0
		showMatrix := os.Getenv("ICESLAB_FRONT_CONTRACT_MATRIX") == "1"
		for i, route := range routes {
			path := panelWebRouteParameter.ReplaceAllString(route.Path, node)
			path = strings.ReplaceAll(path, "*", "fixture")
			req := httptest.NewRequest(route.Method, path, nil)
			// Each registration is an independent visit, below the real edge quota.
			req.RemoteAddr = "192.0.2." + strconv.Itoa(1+i%240) + ":12345"
			reply := httptest.NewRecorder()
			stand.ServeHTTP(reply, req)
			status := reply.Code
			if showMatrix {
				t.Logf("registration\t%s\t%s\t%d", route.Method, route.Path, status)
			}
			switch status {
			case 401, 403:
				native++
				if strings.HasPrefix(route.Path, "/api/") {
					apiNative++
				}
			case 404, 405:
				absent++
				if strings.HasPrefix(route.Path, "/api/") {
					apiAbsent++
				}
			default:
				other++
				if strings.HasPrefix(route.Path, "/api/") {
					apiOther++
				}
				t.Logf("%s %-48s HTTP %d (outside protected match count)", route.Method, route.Path, status)
			}
		}
		t.Logf("Fastify unique registrations (without HEAD/OPTIONS): %d; native protected: %d; 404/405: %d; other: %d", len(routes), native, absent, other)
		t.Logf("Fastify /api/ only: %d; native protected: %d; 404/405: %d; other: %d", apiNative+apiAbsent+apiOther, apiNative, apiAbsent, apiOther)
		sanitizePath := strings.NewReplacer(user, "{user}", node, "{node}", profile, "{profile}", host, "{host}", squad, "{squad}")
		for _, route := range []panelWebRoute{
			{"GET", "/health"}, {"GET", "/api/auth/status"}, {"POST", "/api/auth/login"}, {"GET", "/api/auth/me"},
			{"POST", "/api/auth/logout"}, {"GET", "/api/settings/public"}, {"GET", "/api/dashboard/overview"},
			{"GET", "/api/dashboard/traffic-series?period=30d"}, {"POST", "/api/users"}, {"POST", "/api/users/bulk"},
			{"POST", root + "/reissue-credentials"}, {"DELETE", root}, {"GET", "/api/hwid-devices"},
			{"PUT", "/api/nodes/" + node}, {"POST", "/api/nodes/" + node + "/bootstrap"}, {"PUT", "/api/profiles/" + profile},
			{"GET", "/api/profiles/" + profile + "/revisions"}, {"PUT", "/api/hosts/" + host}, {"PUT", "/api/squads/" + squad},
			{"PUT", "/api/squads/reorder"}, {"POST", "/api/cascades"}, {"GET", "/api/core-releases"},
			{"GET", "/api/dashboard/http-stats?period=24h"}, {"GET", "/api/dashboard/subscription-requests"},
			{"GET", "/api/settings"}, {"GET", "/api/api-tokens"}, {"GET", "/api/auth/2fa/status"},
			{"GET", "/api/srr"}, {"GET", "/api/subscription-templates"},
			{"GET", "/api/rule-sets"}, {"GET", "/api/recipes/registry"},
		} {
			// Use an anonymous request for writes and external/native agent actions.
			status, _ := call(t, route.Method, route.Path, "", route.Method == "GET")
			t.Logf("panel-web %s %s → %d", route.Method, sanitizePath.Replace(route.Path), status)
		}
	})
	t.Run("health distinguishes cache outage from liveness", func(t *testing.T) {
		if err := redisClient.Close(); err != nil {
			t.Fatal("close the synthetic cache client")
		}
		status, body := call(t, "GET", "/health", "", false)
		var health map[string]string
		if status != 503 || json.Unmarshal([]byte(body), &health) != nil ||
			health["status"] != "degraded" || health["db"] != "ok" || health["redis"] != "down" {
			t.Errorf("health after cache outage: HTTP %d", status)
		}
		if status, _ := call(t, "GET", "/-/live", "", false); status != 200 {
			t.Errorf("liveness after cache outage: HTTP %d", status)
		}
	})
}
