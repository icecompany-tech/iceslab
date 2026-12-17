package app

import (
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
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func hostCreateAPITestDatabase(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1") && u.Port() != "" && u.Path == "/iceslab_host_create_api_test" && (u.RawQuery == "" || u.RawQuery == "sslmode=disable") && u.Fragment == ""
}

func TestHostCreateDirectAPISuccessReuseAndRefusal(t *testing.T) {
	dsn := os.Getenv("PANEL_HOST_CREATE_API_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated migrated PANEL_HOST_CREATE_API_TEST_DATABASE_URL")
	}
	if !hostCreateAPITestDatabase(dsn) {
		t.Fatal("requires dedicated loopback iceslab_host_create_api_test")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open isolated database")
	}
	t.Cleanup(pool.Close)
	var fresh bool
	if err := pool.QueryRow(ctx, "SELECT current_database()='iceslab_host_create_api_test' AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM profiles) AND NOT EXISTS(SELECT FROM panel.river_job)").Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected empty host API fixture")
	}
	nodeID, profileID, tokenID := uuid.New(), uuid.New(), uuid.New()
	nodeName := "host-api-node-" + nodeID.String()[:8]
	if _, err := pool.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,'127.0.0.1','online',decode('00','hex'),now())`, nodeID, nodeName); err != nil {
		t.Fatal("seed node", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config,enabled) VALUES($1,$2,'xray','{"subprotocol":"vless","security":"none"}',true)`, profileID, "host-api-profile-"+profileID.String()[:8]); err != nil {
		t.Fatal("seed profile", err)
	}
	token := "icp_" + uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	if _, err := pool.Exec(ctx, `INSERT INTO api_tokens(id,name,token_hash,scopes) VALUES($1,$2,$3,'["hosts:write","hosts:read"]')`, tokenID, "host-api-fixture", hex.EncodeToString(hash[:])); err != nil {
		t.Fatal("seed token")
	}
	t.Cleanup(func() {
		cleanup := context.Background()
		_, _ = pool.Exec(cleanup, `DELETE FROM panel.river_job WHERE args->>'nodeId'=$1`, nodeID.String())
		_, _ = pool.Exec(cleanup, `DELETE FROM hosts WHERE binding_id IN (SELECT id FROM profile_node_bindings WHERE node_id=$1)`, nodeID)
		_, _ = pool.Exec(cleanup, `DELETE FROM profile_node_bindings WHERE node_id=$1`, nodeID)
		_, _ = pool.Exec(cleanup, `DELETE FROM profiles WHERE id=$1`, profileID)
		_, _ = pool.Exec(cleanup, `DELETE FROM nodes WHERE id=$1`, nodeID)
		_, _ = pool.Exec(cleanup, `DELETE FROM api_tokens WHERE id=$1`, tokenID)
	})
	redisServer := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(upstream.Close)
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	p := Parts{Settings: settings.Settings{TSBackend: upstreamURL}, Version: "host-create-test", Redis: rdb, Client: clientip.New(0), Gates: gate.NewStore(rdb), Logger: logger,
		Auth: auth.NewVerifier([]byte(strings.Repeat("a", 32)), auth.NewDBStore(pool, rdb), kernel.SystemClock{}, nil)}
	writers, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := newAPIStandHandler(p, pool, nil, writers, settings.APIStand{PublicOrigin: "https://host-create.test"})
	if err != nil {
		t.Fatal("build API stand", err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	post := func(body string, want int) map[string]any {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/hosts", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("POST /api/hosts status=%d want=%d body=%s", resp.StatusCode, want, data)
		}
		var out map[string]any
		if json.Unmarshal(data, &out) != nil {
			t.Fatalf("invalid response body: %s", data)
		}
		return out
	}
	assertDirectHosts := func(want ...any) {
		t.Helper()
		rows, err := snapshot.ReadDirectHosts(ctx, pool)
		if err != nil {
			t.Fatal("read direct subscription candidates", err)
		}
		got := make(map[string]bool, len(rows))
		for _, row := range rows {
			if row.ProfileID == profileID.String() {
				got[row.ID] = true
			}
		}
		if len(got) != len(want) {
			t.Fatalf("direct subscription has %d hosts, want %d", len(got), len(want))
		}
		for _, id := range want {
			if text, ok := id.(string); !ok || !got[text] {
				t.Fatal("created host missing from direct subscription")
			}
		}
	}
	assertDirectHosts()
	first := post(`{"profileId":"`+profileID.String()+`","nodeId":"`+nodeID.String()+`","port":24447,"remark":"first"}`, http.StatusCreated)
	if first["id"] == nil || first["bindingId"] == nil {
		t.Fatalf("missing host/binding response: %#v", first)
	}
	second := post(`{"profileId":"`+profileID.String()+`","nodeId":"`+nodeID.String()+`","port":24447,"remark":"second"}`, http.StatusCreated)
	if first["bindingId"] != second["bindingId"] || first["id"] == second["id"] {
		t.Fatalf("direct API did not reuse binding safely: first=%#v second=%#v", first, second)
	}
	assertDirectHosts(first["id"], second["id"])
	missing := post(`{"profileId":"`+profileID.String()+`","nodeId":"`+nodeID.String()+`","port":24448,"bindingId":"80000000-0000-4000-8000-000000000001"}`, http.StatusNotFound)
	if missing["error"] != "NOT_FOUND" {
		t.Fatalf("unexpected missing binding refusal: %#v", missing)
	}
	assertDirectHosts(first["id"], second["id"])
	var bindings, hosts, jobs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM profile_node_bindings WHERE node_id=$1`, nodeID).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.node_id=$1`, nodeID).Scan(&hosts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1`, nodeID.String()).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if bindings != 1 || hosts != 2 || jobs != 2 {
		t.Fatalf("direct API state bindings=%d hosts=%d applyJobs=%d want 1/2/2", bindings, hosts, jobs)
	}
}
