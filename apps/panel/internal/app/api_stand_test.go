package app

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func TestAPIStandLocalRoutes(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open test database")
	}
	t.Cleanup(pool.Close)
	redisServer := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	id := uuid.New()
	token := "icp_" + uuid.NewString()
	sum := sha256.Sum256([]byte(token))
	_, err = pool.Exec(ctx, `INSERT INTO api_tokens(id,name,token_hash) VALUES ($1,'api-stand-fixture',$2)`, id, hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal("insert test token")
	}
	name := "test-stand-" + id.String()
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM api_tokens WHERE id=$1`, id); err != nil {
			t.Error("clean up test token")
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM regions WHERE name=$1`, name); err != nil {
			t.Error("clean up test region")
		}
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := Parts{Version: "test", Redis: rdb,
		Client: clientip.New(0), Gates: gate.NewStore(rdb), Logger: logger,
		Auth: auth.NewVerifier([]byte(strings.Repeat("a", 32)), auth.NewDBStore(pool, rdb), kernel.SystemClock{}, func(string, error) {}),
	}
	writer, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := newAPIStandHandler(p, pool, nil, writer, settings.APIStand{PublicOrigin: "https://stand.test"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	call := func(method, path, payload string, authorized bool, status int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		if authorized {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s status=%d, want %d: %.400s", method, path, resp.StatusCode, status, body)
		}
		return string(body)
	}
	// The shared JSON middleware owns the body. Check omission through the
	// real HTTP stack, independently of the published OpenAPI required flag.
	for _, route := range []struct{ method, path string }{
		{"PUT", "/api/hosts/reorder"},
		{"POST", "/api/named-outbounds"},
		{"PUT", "/api/named-outbounds/{id}"},
		{"POST", "/api/node-policies"},
		{"PUT", "/api/node-policies/{id}"},
		{"POST", "/api/profiles"},
		{"PUT", "/api/profiles/{id}"},
		{"POST", "/api/profiles/{id}/revisions/{revision}/restore"},
		{"POST", "/api/regions"},
		{"PUT", "/api/regions/{id}"},
		{"POST", "/api/route-policies"},
		{"PUT", "/api/route-policies/{id}"},
		{"POST", "/api/routing-presets"},
		{"PUT", "/api/routing-presets/{id}"},
		{"POST", "/api/squads"},
		{"PUT", "/api/squads/reorder"},
		{"PUT", "/api/squads/{id}"},
		{"POST", "/api/srr"},
		{"PUT", "/api/srr/reorder"},
		{"POST", "/api/srr/test"},
		{"PUT", "/api/srr/{id}"},
		{"POST", "/api/subscription-templates"},
		{"POST", "/api/subscription-templates/dry-run"},
		{"POST", "/api/subscription-templates/import"},
		{"PUT", "/api/subscription-templates/{id}"},
		{"POST", "/api/users"},
		{"POST", "/api/users/bulk"},
		{"PUT", "/api/users/{id}"},
	} {
		path := strings.NewReplacer("{id}", id.String(), "{revision}", "1").Replace(route.path)
		call(route.method, path, "", true, http.StatusBadRequest)
	}
	call("POST", "/api/subscription-templates/"+id.String()+"/revisions/1/restore", "", true, http.StatusForbidden)
	checkCascadeNodeDeletion(t, pool, call)
	call("GET", "/-/live", "", false, 200)
	call("GET", "/health", "", false, 200)
	publicKey, privateKey := name+"-public", name+"-private"
	_, err = pool.Exec(ctx, `INSERT INTO app_settings(key,value,is_public,updated_at) VALUES ($1,'{"example":[1,false,null]}',true,now()),($2,'"secret-fixture"',false,now())`, publicKey, privateKey)
	if err != nil {
		t.Fatal("create public settings fixture", err)
	}
	t.Cleanup(func() {
		_, e := pool.Exec(context.Background(), `DELETE FROM app_settings WHERE key IN ($1,$2)`, publicKey, privateKey)
		if e != nil {
			t.Error(e)
		}
	})
	var settingsBody map[string]json.RawMessage
	if e := json.Unmarshal([]byte(call("GET", "/api/settings/public", "", false, 200)), &settingsBody); e != nil || settingsBody[privateKey] != nil || !strings.Contains(string(settingsBody[publicKey]), "example") {
		t.Fatal("public settings visibility")
	}
	if got := call("GET", "/api/auth/status", "", false, 200); !strings.Contains(got, "stand.test") {
		t.Fatal("missing configured subscription origin")
	}
	call("GET", "/api/auth/me", "", false, 401)
	call("GET", "/api/subscription-templates", "", false, 401)
	for _, path := range []string{"/api/subscription-templates/missing/revisions", "/api/subscription-templates/missing/revisions/1/diff"} {
		call("GET", path, "", false, 401)
		if got := call("GET", path, "", true, 403); !strings.Contains(got, "TEMPLATE_HISTORY_ADMIN_ONLY") {
			t.Fatal("unexpected template history refusal")
		}
	}
	if got := call("POST", "/api/nodes/"+id.String()+"/hysteria-tls/rotate", "", true, 404); !strings.Contains(got, "NOT_FOUND") {
		t.Fatal("unexpected missing Hysteria node response")
	}
	if got := call("POST", "/api/route-policies", "[]", true, 400); !strings.Contains(got, "VALIDATION_ERROR") || strings.Contains(got, "read route policy") {
		t.Fatal("unexpected route policy body refusal")
	}
	if got := call("POST", "/api/named-outbounds", `{"name":"invalid-port","type":"socks","config":{"server":"test.invalid","port":0}}`, true, 400); !strings.Contains(got, "VALIDATION_ERROR") || !strings.Contains(got, `["config","port"]`) {
		t.Fatal("missing nested outbound validation issue")
	}
	call("POST", "/api/hosts", "{}", false, 401)
	call("POST", "/api/hosts", "{}", true, 400)
	if got := call("POST", "/api/hosts", `{"remark":"fixture","bindingId":"80000000-0000-4000-8000-000000000001"}`, true, 404); !strings.Contains(got, "NOT_FOUND") {
		t.Fatal("unexpected missing binding refusal")
	}
	call("POST", "/api/profiles/generate-keypair", "", false, 401)
	for _, query := range []string{"", "?protocol=amneziawg", "?protocol=xray"} {
		body := call("POST", "/api/profiles/generate-keypair"+query, "", true, 200)
		var pair struct {
			Private string `json:"privateKey"`
			Public  string `json:"publicKey"`
		}
		enc := base64.StdEncoding
		if query == "?protocol=xray" {
			enc = base64.RawURLEncoding
		}
		if json.Unmarshal([]byte(body), &pair) != nil {
			t.Fatal("invalid key pair envelope")
		}
		priv, err1 := enc.DecodeString(pair.Private)
		pub, err2 := enc.DecodeString(pair.Public)
		key, err3 := ecdh.X25519().NewPrivateKey(priv)
		if err1 != nil || err2 != nil || err3 != nil || !bytes.Equal(key.PublicKey().Bytes(), pub) {
			t.Fatal("invalid profile key pair")
		}
	}
	for _, q := range []string{"?protocol=", "?protocol=other", "?protocol=xray&protocol=xray"} {
		call("POST", "/api/profiles/generate-keypair"+q, "", true, 400)
	}
	call("POST", "/api/profiles", "{}", false, 401)
	if got := call("POST", "/api/profiles", "{}", true, 400); !strings.Contains(got, "VALIDATION_ERROR") {
		t.Fatal("unexpected profile validation refusal")
	}
	call("GET", "/api/regions", "", false, 401)
	call("POST", "/api/nodes", "{}", false, 401)
	call("POST", "/api/nodes", "{}", true, 400)
	for _, body := range []string{`{"maxUsers":100001}`, `{"domain":""}`, `{"address":"host:+80"}`, `{"dns":{"servers":[]}}`, `{"coreVersions":{"unknown":null}}`} {
		if got := call("PUT", "/api/nodes/"+id.String(), body, true, 400); !strings.Contains(got, "VALIDATION_ERROR") {
			t.Errorf("invalid node edit should return a validation error for %s", body)
		}
	}
	call("POST", "/api/nodes", `{"name":"Created","address":"192.0.2.131","coreRecipes":{}}`, true, 403)
	// No canonical panel origin in this fixture. Never put the raw request host in a payload.
	call("POST", "/api/nodes", `{"name":"Created","address":"192.0.2.131"}`, true, 503)

	call("GET", "/api/system/version", "", false, 401)
	call("GET", "/api/users/by-username/"+name, "", true, 404)
	call("GET", "/api/users/"+id.String()+"/endpoints", "", true, 404)
	if got := call("GET", "/api/hwid-devices?limit=bad", "", true, 403); !strings.Contains(got, "ADMIN_ONLY") {
		t.Fatal("inventory allowed a full token past the session guard")
	}
	call("GET", "/api/users/"+id.String()+"/hwid-devices", "", true, 200)
	call("POST", "/api/users/"+id.String()+"/revoke", "", true, 404)
	body := call("POST", "/api/regions", `{"name":"`+name+`","code":"`+id.String()[:8]+`"}`, true, 201)
	var row struct{ ID string }
	if err := json.Unmarshal([]byte(body), &row); err != nil || row.ID == "" {
		t.Fatal("missing region id")
	}
	if !strings.Contains(call("GET", "/api/regions", "", true, 200), name) {
		t.Fatal("read missed committed write")
	}
	call("DELETE", "/api/regions/"+row.ID, "", true, 204)
	// The local handler is the standard net/http mux, so an unknown route must
	// keep its exact plain-text NotFound contract rather than a legacy JSON body.
	unknown, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/nonexistent-operator-action", nil)
	if err != nil {
		t.Fatal(err)
	}
	unknown.Header.Set("Authorization", "Bearer "+token)
	unknownResp, err := server.Client().Do(unknown)
	if err != nil {
		t.Fatal(err)
	}
	unknownBody, readErr := io.ReadAll(unknownResp.Body)
	_ = unknownResp.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if unknownResp.StatusCode != http.StatusNotFound || string(unknownBody) != "404 page not found\n" || unknownResp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("unexpected local 404 response: status=%d content-type=%q body=%q", unknownResp.StatusCode, unknownResp.Header.Get("Content-Type"), unknownBody)
	}
	report := call("GET", "/api/dashboard/http-stats?period=1h", "", true, 200)
	if !strings.Contains(report, "GET /api/users/:id/endpoints") || !strings.Contains(report, "GET /api/auth/status") || strings.Contains(report, id.String()) || strings.Contains(report, "nonexistent-operator-action") {
		t.Fatal("HTTP metrics must use registered templates only")
	}
	if got := call("GET", "/api/audit?offset=wrong", "", true, 403); !strings.Contains(got, "AUDIT_ADMIN_ONLY") {
		t.Fatal("audit session guard failed")
	}
	// The static reorder route must reach Catalog locally, with its own HTTP
	// method, scope and selectable operation. A generic 404 cannot prove this.
	const reorder = "/api/hosts/reorder"
	missing := `{"hostIds":["` + id.String() + `"]}`
	call(http.MethodPut, reorder, missing, false, http.StatusUnauthorized)
	for _, tc := range []struct {
		scopes, operations string
		status             int
	}{
		{`["hosts:read"]`, `["PUT /api/hosts/reorder"]`, http.StatusForbidden},
		{`["hosts:write"]`, `["GET /api/hosts/:id/freshness"]`, http.StatusForbidden},
		{`["hosts:write"]`, `["PUT /api/hosts/reorder"]`, http.StatusNotFound},
	} {
		if _, err := pool.Exec(ctx, `UPDATE api_tokens SET scopes=$2::jsonb, operations=$3::jsonb WHERE id=$1`, id, tc.scopes, tc.operations); err != nil {
			t.Fatal(err)
		}
		got := call(http.MethodPut, reorder, missing, true, tc.status)
		if tc.status == http.StatusNotFound && !strings.Contains(got, "Host "+id.String()+" not found") {
			t.Fatal("expected the host writer's missing-ID response")
		}
	}
	redisServer.SetError("LOADING Redis is loading the dataset in memory")
	call("GET", "/health", "", false, http.StatusServiceUnavailable)
	redisServer.SetError("")
	if got := call("GET", "/health", "", false, http.StatusOK); !strings.Contains(got, `"redis":"ok"`) || !strings.Contains(got, `"db":"ok"`) {
		t.Fatalf("unexpected recovered dependency state %s", got)
	}
	redisServer.Close()
	if got := call("GET", "/health", "", false, 503); !strings.Contains(got, `"redis":"down"`) || !strings.Contains(got, `"db":"ok"`) {
		t.Fatalf("unexpected dependency state %s", got)
	}
}

func checkCascadeNodeDeletion(t *testing.T, pool *pgxpool.Pool, call func(string, string, string, bool, int) string) {
	t.Helper()
	ctx := t.Context()
	node := uuid.New()
	label := "guard-" + node.String()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())`, node, label, label+".invalid")
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM nodes WHERE id=$1", node); err != nil {
			t.Error(err)
		}
	})
	path := "/api/nodes/" + node.String()
	var want []string
	var ids []uuid.UUID
	for i, kind := range []string{"direction", "hop", "position"} {
		cid := uuid.New()
		ids = append(ids, cid)
		cascade := kind + "-" + node.String()
		exec(`INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,$2,$3,now())`, cid, cascade, i != 0)
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), "DELETE FROM cascades WHERE id=$1", cid); err != nil {
				t.Error(err)
			}
		})
		switch kind {
		case "direction":
			exec(`INSERT INTO cascade_directions(id,cascade_id,tag,country_code) VALUES($1,$1,1,'NL')`, cid)
			exec(`INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)`, cid, node)
		case "hop":
			exec(`INSERT INTO cascade_hops(id,cascade_id,node_id,position) VALUES($1,$1,$2,0)`, cid, node)
		case "position":
			exec(`INSERT INTO cascade_positions(id,cascade_id,position) VALUES($1,$1,0)`, cid)
			exec(`INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)`, cid, node)
		}
		want = append(want, cascade)
		got := call("DELETE", path, "", true, 409)
		var body struct {
			Error, Message string
			Cascades       []string
		}
		if err := json.Unmarshal([]byte(got), &body); err != nil || body.Error != "NODE_IN_USE_BY_CASCADE" || !strings.Contains(body.Message, label) || !slices.Equal(body.Cascades, want) {
			t.Fatalf("unexpected %s refusal: %s", kind, got)
		}
		var intact bool
		if err := pool.QueryRow(ctx, `SELECT deleted_at IS NULL AND heartbeat_secret='fixture' FROM nodes WHERE id=$1`, node).Scan(&intact); err != nil || !intact {
			t.Fatal("refused deletion changed node")
		}
	}

	exec("DELETE FROM cascades WHERE id=ANY($1::uuid[])", ids)
	call("DELETE", path, "", true, 204)
	call("DELETE", path, "", true, 404)
}
