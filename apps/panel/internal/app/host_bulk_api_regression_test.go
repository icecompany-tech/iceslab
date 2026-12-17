package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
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

func bulkAPITestDatabase(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") &&
		(u.Hostname() == "127.0.0.1" || u.Hostname() == "::1") &&
		u.Port() != "" && u.Path == "/iceslab_host_create_api_test" &&
		(u.RawQuery == "" || u.RawQuery == "sslmode=disable") && u.Fragment == ""
}

func callBulkConcurrent(baseURL, bearer, path string, body any) (int, []byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func TestBulkHostsHTTPStandRegression(t *testing.T) {
	dsn := os.Getenv("PANEL_HOST_CREATE_API_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated migrated PANEL_HOST_CREATE_API_TEST_DATABASE_URL")
	}
	if !bulkAPITestDatabase(dsn) {
		t.Fatal("requires dedicated loopback iceslab_host_create_api_test")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open isolated database")
	}
	t.Cleanup(pool.Close)
	var empty bool
	if err := pool.QueryRow(ctx, "SELECT current_database()='iceslab_host_create_api_test' AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM profiles) AND NOT EXISTS(SELECT FROM hosts) AND NOT EXISTS(SELECT FROM panel.river_job) AND NOT EXISTS(SELECT FROM host_bulk_receipts)").Scan(&empty); err != nil || !empty {
		t.Fatal("expected empty bulk fixture")
	}
	nodeID, profileID, hysteriaID, tokenID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,'127.0.0.1','online',decode('00','hex'),now())`, nodeID, "bulk-node-"+nodeID.String()[:8]); err != nil {
		t.Fatal("seed node", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config,enabled) VALUES($1,$2,'xray','{"network":"tcp","security":"none"}',true)`, profileID, "bulk-profile-"+profileID.String()[:8]); err != nil {
		t.Fatal("seed profile", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config,enabled) VALUES($1,$2,'hysteria','{"masqueradeUrl":"https://example.invalid"}',true)`, hysteriaID, "bulk-hysteria-"+hysteriaID.String()[:8]); err != nil {
		t.Fatal("seed hysteria profile", err)
	}
	token := "icp_" + uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	if _, err := pool.Exec(ctx, `INSERT INTO api_tokens(id,name,token_hash,scopes) VALUES($1,'bulk-fixture',$2,'["hosts:read","hosts:write"]')`, tokenID, hex.EncodeToString(hash[:])); err != nil {
		t.Fatal("seed token", err)
	}
	readToken := "icp_" + uuid.NewString()
	readHash := sha256.Sum256([]byte(readToken))
	readID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO api_tokens(id,name,token_hash,scopes) VALUES($1,'bulk-read-fixture',$2,'["hosts:read"]')`, readID, hex.EncodeToString(readHash[:])); err != nil {
		t.Fatal("seed read token", err)
	}
	t.Cleanup(func() {
		cleanup := context.Background()
		_, _ = pool.Exec(cleanup, `DELETE FROM host_bulk_receipts WHERE actor_key=$1`, "token:"+tokenID.String())
		_, _ = pool.Exec(cleanup, `DELETE FROM panel.river_job WHERE args->>'nodeId'=$1`, nodeID.String())
		_, _ = pool.Exec(cleanup, `DELETE FROM hosts WHERE binding_id IN (SELECT id FROM profile_node_bindings WHERE node_id=$1)`, nodeID)
		_, _ = pool.Exec(cleanup, `DELETE FROM profile_node_bindings WHERE node_id=$1`, nodeID)
		_, _ = pool.Exec(cleanup, `DELETE FROM profiles WHERE id IN ($1,$2)`, profileID, hysteriaID)
		_, _ = pool.Exec(cleanup, `DELETE FROM nodes WHERE id=$1`, nodeID)
		_, _ = pool.Exec(cleanup, `DELETE FROM api_tokens WHERE id IN ($1,$2)`, tokenID, readID)
	})
	redisServer := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(upstream.Close)
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	parts := Parts{Settings: settings.Settings{TSBackend: upstreamURL}, Version: "bulk-host-test", Redis: rdb, Client: clientip.New(0), Gates: gate.NewStore(rdb), Logger: logger,
		Auth: auth.NewVerifier([]byte(strings.Repeat("a", 32)), auth.NewDBStore(pool, rdb), kernel.SystemClock{}, nil)}
	newHandler := func() http.Handler {
		writers, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
		if err != nil {
			t.Fatal("build writers", err)
		}
		h, err := newAPIStandHandler(parts, pool, nil, writers, settings.APIStand{PublicOrigin: "https://bulk-host.test"})
		if err != nil {
			t.Fatal("build API stand", err)
		}
		return h
	}
	handler := newHandler()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	call := func(baseURL, bearer, path string, body any) (int, []byte) {
		t.Helper()
		var payload []byte
		if body != nil {
			payload, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, data
	}
	items := []map[string]any{
		{"profileId": profileID.String(), "nodeId": nodeID.String(), "port": 24491, "remark": "manual-lower-bound"},
		{"profileId": profileID.String(), "nodeId": nodeID.String(), "remark": "auto-first"},
		{"profileId": profileID.String(), "nodeId": nodeID.String(), "remark": "auto-second"},
	}
	rng := map[string]any{"start": 30000, "end": 30002}
	base := map[string]any{"items": items, "portRange": rng}
	if status, _ := call(server.URL, "", "/api/hosts/bulk/preview", base); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated preview status=%d", status)
	}
	status, body := call(server.URL, readToken, "/api/hosts/bulk", map[string]any{"items": items, "portRange": rng, "planHash": strings.Repeat("0", 64)})
	if status != http.StatusForbidden {
		t.Fatalf("read-only apply status=%d body=%s", status, body)
	}
	status, body = call(server.URL, token, "/api/hosts/bulk/preview", base)
	if status != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", status, body)
	}
	var plan struct {
		PlanHash string           `json:"planHash"`
		Items    []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(body, &plan); err != nil || len(plan.Items) != 3 || len(plan.PlanHash) != 64 {
		t.Fatalf("invalid preview body: %s", body)
	}
	var hosts int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM hosts").Scan(&hosts); err != nil || hosts != 0 {
		t.Fatalf("preview wrote hosts=%d err=%v", hosts, err)
	}
	applyBody := map[string]any{"items": items, "portRange": rng, "planHash": plan.PlanHash}
	// Two first applies race on the same preview. Each helper has independent
	// request/body/error state; the durable receipt must make both responses
	// identical and create rows only once.
	var concurrent sync.WaitGroup
	statuses := make([]int, 2)
	bodies := make([][]byte, 2)
	errs := make([]error, 2)
	for i := range statuses {
		concurrent.Add(1)
		go func(i int) {
			defer concurrent.Done()
			statuses[i], bodies[i], errs[i] = callBulkConcurrent(server.URL, token, "/api/hosts/bulk", applyBody)
		}(i)
	}
	concurrent.Wait()
	if errs[0] != nil || errs[1] != nil || statuses[0] != http.StatusCreated || statuses[1] != http.StatusCreated || string(bodies[0]) != string(bodies[1]) {
		t.Fatalf("concurrent first apply statuses=%v errors=%v equal=%v", statuses, errs, string(bodies[0]) == string(bodies[1]))
	}
	body = bodies[0]
	var applied struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(body, &applied); err != nil || len(applied.Items) != 3 {
		t.Fatalf("invalid apply body: %s", body)
	}
	status, retry := call(server.URL, token, "/api/hosts/bulk", applyBody)
	if status != http.StatusCreated || string(retry) != string(body) {
		t.Fatalf("idempotent retry status=%d bodyChanged=%v", status, string(retry) != string(body))
	}
	stalePreview := map[string]any{"items": []map[string]any{{"profileId": profileID.String(), "nodeId": nodeID.String(), "remark": "stale"}}, "portRange": map[string]any{"start": 30100, "end": 30100}}
	status, staleBody := call(server.URL, token, "/api/hosts/bulk/preview", stalePreview)
	if status != http.StatusOK {
		t.Fatalf("stale preview status=%d body=%s", status, staleBody)
	}
	var stalePlan struct {
		PlanHash string `json:"planHash"`
	}
	if err := json.Unmarshal(staleBody, &stalePlan); err != nil {
		t.Fatal(err)
	}
	staleApply := map[string]any{"items": stalePreview["items"], "portRange": map[string]any{"start": 30101, "end": 30101}, "planHash": stalePlan.PlanHash}
	status, staleErr := call(server.URL, token, "/api/hosts/bulk", staleApply)
	if status != http.StatusConflict || !strings.Contains(string(staleErr), "BULK_PLAN_CHANGED") {
		t.Fatalf("stale apply status=%d body=%s", status, staleErr)
	}
	// A fresh handler simulates a process restart; an existing binding remains reusable.
	restarted := newHandler()
	restartServer := httptest.NewServer(restarted)
	t.Cleanup(restartServer.Close)
	status, restartPreview := call(restartServer.URL, token, "/api/hosts/bulk/preview", map[string]any{"items": []map[string]any{{"bindingId": applied.Items[0]["bindingId"], "remark": "after-restart"}}})
	if status != http.StatusOK {
		t.Fatalf("restart preview status=%d body=%s", status, restartPreview)
	}
	var restartPlan struct {
		PlanHash string `json:"planHash"`
	}
	if err := json.Unmarshal(restartPreview, &restartPlan); err != nil {
		t.Fatal(err)
	}
	restartBody := map[string]any{"items": []map[string]any{{"bindingId": applied.Items[0]["bindingId"], "remark": "after-restart"}}, "planHash": restartPlan.PlanHash}
	status, _ = call(restartServer.URL, token, "/api/hosts/bulk", restartBody)
	if status != http.StatusCreated {
		t.Fatalf("restart apply status=%d", status)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM hosts").Scan(&hosts); err != nil || hosts != 4 {
		t.Fatalf("partial/duplicate bulk state hosts=%d err=%v", hosts, err)
	}
	// A one-slot Hysteria range is a separate real preview/apply and must not
	// borrow the xray assignment or leave a partial row on a later item.
	hysteriaItems := []map[string]any{{"profileId": hysteriaID.String(), "nodeId": nodeID.String(), "remark": "hysteria-one-slot"}}
	hysteriaRange := map[string]any{"start": 24500, "end": 24500}
	status, hysteriaPreview := call(server.URL, token, "/api/hosts/bulk/preview", map[string]any{"items": hysteriaItems, "portRange": hysteriaRange})
	if status != http.StatusOK {
		t.Fatalf("hysteria preview status=%d body=%s", status, hysteriaPreview)
	}
	var hysteriaPlan struct {
		PlanHash string `json:"planHash"`
	}
	if err := json.Unmarshal(hysteriaPreview, &hysteriaPlan); err != nil {
		t.Fatal(err)
	}
	status, _ = call(server.URL, token, "/api/hosts/bulk", map[string]any{"items": hysteriaItems, "portRange": hysteriaRange, "planHash": hysteriaPlan.PlanHash})
	if status != http.StatusCreated {
		t.Fatalf("hysteria apply status=%d", status)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM hosts").Scan(&hosts); err != nil || hosts != 5 {
		t.Fatalf("hysteria materialization hosts=%d err=%v", hosts, err)
	}
	var bindings, revision, jobs, receipts int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM profile_node_bindings WHERE node_id=$1", nodeID).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT desired_revision FROM nodes WHERE id=$1", nodeID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", nodeID.String()).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM host_bulk_receipts WHERE actor_key=$1", "token:"+tokenID.String()).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if bindings != 4 || revision != 5 || jobs != 5 || receipts != 3 {
		t.Fatalf("bulk material state bindings=%d revision=%d jobs=%d receipts=%d want 4/5/5/3", bindings, revision, jobs, receipts)
	}
}
