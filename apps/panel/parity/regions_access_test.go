package parity_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type regionRequest struct {
	Method string `json:"method"`
	Bearer string `json:"bearer,omitempty"`
}

type regionScenario struct {
	name string
	req  regionRequest
	want int
}

type regionAnswer struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// With ICESLAB_BACKEND set to blackhole/apps/panel-backend (dependencies and
// generated Prisma client installed), set REGIONS_PARITY_DATABASE_URL to an empty,
// migrated, local PostgreSQL database named iceslab_regions_parity with its session time zone set to UTC.
// From apps/panel: go test ./parity -run '^TestRegionsAccessParity$' -count=1
func TestRegionsAccessParity(t *testing.T) {
	dsn := os.Getenv("REGIONS_PARITY_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires the isolated database REGIONS_PARITY_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgresql" && u.Scheme != "postgres") || !net.ParseIP(u.Hostname()).IsLoopback() ||
		u.Path != "/iceslab_regions_parity" || (u.RawQuery != "" && u.RawQuery != "sslmode=disable") {
		t.Fatal("expected a loopback PostgreSQL URL for iceslab_regions_parity (use a numeric IP)")
	}
	backend := os.Getenv("ICESLAB_BACKEND")
	if !filepath.IsAbs(backend) {
		t.Fatal("set ICESLAB_BACKEND to the absolute path of the blackhole apps/panel-backend checkout")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("cannot open the regions parity database")
	}
	t.Cleanup(pool.Close)
	// Serialise runs against this dedicated DB before inspecting or seeding it.
	lock, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("cannot connect to the regions parity database")
	}
	t.Cleanup(lock.Release)
	var ready bool
	err = lock.QueryRow(ctx, `SELECT current_database() = 'iceslab_regions_parity'
		AND pg_try_advisory_lock(219058043)
		AND EXISTS (SELECT 1 FROM _prisma_migrations WHERE migration_name = '20261129173000_api_token_operations'
		            AND finished_at IS NOT NULL AND rolled_back_at IS NULL)
		AND NOT EXISTS (SELECT 1 FROM regions) AND NOT EXISTS (SELECT 1 FROM nodes)
		AND NOT EXISTS (SELECT 1 FROM admin_users) AND NOT EXISTS (SELECT 1 FROM api_tokens)`).Scan(&ready)
	if err != nil || !ready {
		t.Fatal("regions parity requires an idle, migrated database with empty fixture tables")
	}

	r := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: r.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	secret, admin := uuid.NewString(), uuid.NewString()
	clock := kernel.SystemClock{}
	verifier := auth.NewVerifier([]byte(secret), auth.NewDBStore(pool, rdb), clock, nil)
	handler := app.ShadowRoutes(pool, rdb, clock, stubAgent{}, "parity", verifier)
	mux := http.NewServeMux()
	mux.Handle("GET /api/regions", handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	execDB := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(sql string, args ...any) {
		t.Helper()
		t.Cleanup(func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := pool.Exec(cleanCtx, sql, args...); err != nil {
				t.Error(err)
			}
		})
	}
	execDB(`INSERT INTO admin_users (id,username,password_hash,updated_at) VALUES ($1,'regions-parity','fixture',now())`, admin)
	remove(`DELETE FROM admin_users WHERE id=$1`, admin)
	token := func(scopes string, operations any) string {
		t.Helper()
		plain := "icp_" + uuid.NewString()
		sum := sha256.Sum256([]byte(plain))
		id := uuid.NewString()
		execDB(`INSERT INTO api_tokens (id,name,token_hash,scopes,operations,created_by_admin_id,last_used_at)
			VALUES ($1,'parity',$2,$3::jsonb,$4::jsonb,$5,now())`, id, hex.EncodeToString(sum[:]), scopes, operations, admin)
		remove(`DELETE FROM api_tokens WHERE id=$1`, id)
		return plain
	}
	now := clock.Now()
	session := hs256(t, map[string]any{"sub": admin, "jti": uuid.NewString(), "iatMs": now.UnixMilli(), "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}, secret)
	selected := token(`["regions:read"]`, `["GET /api/regions"]`)
	legacy := token(`[]`, nil)
	compare := func(cases []regionScenario, wantRows json.RawMessage) {
		t.Helper()
		expected := readRegionsFromTS(t, backend, dsn, r.Addr(), secret, cases)
		for i, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				checkRegionsReply(t, server, c, expected[i], wantRows)
			})
		}
	}
	compare([]regionScenario{{"empty", regionRequest{"GET", session}, 200}}, json.RawMessage(`{"regions":[]}`))
	z, a := uuid.NewString(), uuid.NewString()
	execDB(`INSERT INTO regions (id,name,code,created_at,updated_at)
		VALUES ($1,'Zulu','Z','2026-01-05 15:04:01.789654+03','2026-01-05 15:05:01.987654+03'),
		       ($2,'Alpha','A','2026-01-05 15:04:01.789654+03','2026-01-05 15:05:01.987654+03')`, z, a)
	remove(`DELETE FROM regions WHERE id IN ($1,$2)`, a, z)
	n1, n2 := uuid.NewString(), uuid.NewString()
	execDB(`INSERT INTO nodes (id,name,address,region_id,heartbeat_secret,updated_at,deleted_at)
		VALUES ($1,'active','192.0.2.1',$3,'fixture',now(),null),($2,'retired','192.0.2.2',$3,'fixture',now(),now())`, n1, n2, z)
	remove(`DELETE FROM nodes WHERE id IN ($1,$2)`, n1, n2)
	want := json.RawMessage(fmt.Sprintf(`{"regions":[
		{"id":"%s","name":"Alpha","code":"A","nodeCount":0,
		 "createdAt":"2026-01-05T12:04:01.789Z","updatedAt":"2026-01-05T12:05:01.987Z"},
		{"id":"%s","name":"Zulu","code":"Z","nodeCount":2,
		 "createdAt":"2026-01-05T12:04:01.789Z","updatedAt":"2026-01-05T12:05:01.987Z"}
	]}`, a, z))
	compare([]regionScenario{
		{"operator", regionRequest{"GET", session}, 200},
		{"legacy", regionRequest{"GET", legacy}, 200},
		{"selected", regionRequest{"GET", selected}, 200},
		{"anonymous", regionRequest{"GET", ""}, 401},
		{"empty_selection", regionRequest{"GET", token(`["*"]`, `[]`)}, 403},
		{"other_scope", regionRequest{"GET", token(`["nodes:read"]`, `["GET /api/regions"]`)}, 403},
		{"other_operation", regionRequest{"GET", token(`["regions:read"]`, `["POST /api/regions"]`)}, 403},
		{"malformed_selection", regionRequest{"GET", token(`["*"]`, `["GET /api/regions",null]`)}, 403},
		{"implicit_head", regionRequest{"HEAD", legacy}, 200},
		{"selected_head", regionRequest{"HEAD", selected}, 403},
	}, want)
	sum := sha256.Sum256([]byte(selected))
	execDB(`DELETE FROM api_tokens WHERE token_hash=$1 AND created_by_admin_id=$2`, hex.EncodeToString(sum[:]), admin)
	compare([]regionScenario{{"after_revocation", regionRequest{"GET", selected}, 401}}, want)
}

// Ask the installed reference application for the whole phase in one process.
func readRegionsFromTS(t *testing.T, backend, dsn, redisAddr, secret string, cases []regionScenario) []regionAnswer {
	t.Helper()
	helper, err := filepath.Abs("regions-oracle.mjs")
	if err != nil {
		t.Fatal(err)
	}
	input := make([]regionRequest, len(cases))
	for i, c := range cases {
		input[i] = c.req
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "node", "--import", "tsx", helper)
	cmd.Dir = backend
	cmd.Env = []string{
		"DATABASE_URL=" + dsn, "REDIS_URL=redis://" + redisAddr, "JWT_SECRET=" + secret,
		"NODE_ENV=test", "LOG_LEVEL=fatal", "PUBLIC_URL=http://127.0.0.1",
	}
	for _, key := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "LOCALAPPDATA"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Stdin = bytes.NewReader(raw)
	output, err := cmd.Output()
	if failure, ok := err.(*exec.ExitError); ok && failure.ExitCode() == 78 {
		t.Fatal("regions parity requires UTC sessions for the Prisma timestamp oracle")
	}
	if err != nil {
		t.Fatalf("TypeScript regions oracle failed: %v (requires installed blackhole dependencies and generated client)", err)
	}
	var expected []regionAnswer
	if json.Unmarshal(output, &expected) != nil || len(expected) != len(cases) {
		t.Fatal("invalid response from the regions oracle")
	}
	return expected
}

func checkRegionsReply(t *testing.T, server *httptest.Server, c regionScenario, ts regionAnswer, wantRows json.RawMessage) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), c.req.Method, server.URL+"/api/regions", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.req.Bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.req.Bearer)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != c.want || ts.Status != c.want {
		t.Fatalf("status Go %d, TypeScript %d, want %d", res.StatusCode, ts.Status, c.want)
	}
	if c.req.Method == http.MethodHead {
		if len(got) != 0 || string(ts.Body) != "null" {
			t.Fatal("HEAD returned a body")
		}
		return
	}
	var goBody, tsBody any
	if json.Unmarshal(got, &goBody) != nil || json.Unmarshal(ts.Body, &tsBody) != nil || !reflect.DeepEqual(goBody, tsBody) {
		t.Fatal("JSON differs between the registered Go and TypeScript handlers")
	}
	if c.want == http.StatusOK {
		var wanted any
		if json.Unmarshal(wantRows, &wanted) != nil || !reflect.DeepEqual(tsBody, wanted) {
			t.Fatal("unexpected regions, ordering, counts or timestamps")
		}
	}
}
