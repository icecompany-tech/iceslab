package parity_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func syntheticReadSession(t *testing.T, pool *pgxpool.Pool, secret string) (string, string) {
	t.Helper()
	var adminID string
	err := pool.QueryRow(t.Context(), "SELECT id::text FROM admin_users WHERE username='c2-parity-fixture' AND deleted_at IS NULL").Scan(&adminID)
	if err != nil {
		t.Fatal("cannot resolve synthetic C2 administrator")
	}
	session := hs256(t, map[string]any{
		"sub": adminID, "jti": uuid.NewString(), "iatMs": frozenNow.UnixMilli(),
		"iat": frozenNow.Unix(), "exp": frozenNow.Add(time.Hour).Unix(),
	}, secret)
	return adminID, session
}

type readAccessRequest struct {
	URL    string `json:"url"`
	Cookie string `json:"cookie,omitempty"`
	Bearer string `json:"bearer,omitempty"`
}

func TestReadsAccess(t *testing.T) {
	dsn, answersFile, secret := os.Getenv("READS_DATABASE_URL"), os.Getenv("READS_ANSWERS"), os.Getenv("READS_JWT_SECRET")
	if dsn == "" && answersFile == "" && secret == "" {
		t.Skip("needs a read pass on the isolated C2 fixtures and a synthetic JWT secret")
	}
	if dsn == "" || answersFile == "" || secret == "" {
		t.Fatal("set READS_DATABASE_URL, READS_ANSWERS and READS_JWT_SECRET for the access matrix")
	}
	db, dbErr := url.Parse(dsn)
	rds, redisErr := url.Parse(os.Getenv("READS_REDIS_URL"))
	if dbErr != nil || redisErr != nil || db.Hostname() != "127.0.0.1" || db.Path != "/iceslab_c2copy" ||
		rds.Hostname() != "127.0.0.1" || rds.Path != "/7" {
		t.Fatal("expected the isolated loopback C2 database and Redis 7")
	}
	backend := os.Getenv("ICESLAB_BACKEND")
	if !filepath.IsAbs(backend) {
		t.Fatal("set ICESLAB_BACKEND to the absolute Fastify backend path")
	}
	raw, err := os.ReadFile(answersFile)
	if err != nil {
		t.Fatal("cannot read oracle cases")
	}
	answers, err := decodeReadAnswers(raw)
	if err != nil {
		t.Fatal(err)
	}
	examples := make(map[string]readAnswer)
	for _, a := range answers {
		if a.Route == delegatedReadRoute {
			continue // The authoritative backend issues credentials and can allocate a peer.
		}
		old, exists := examples[a.Route]
		if !exists || (old.Status >= 300 && a.Status < 300) {
			examples[a.Route] = a
		}
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("cannot open C2 PostgreSQL")
	}
	defer pool.Close()
	opts, err := redis.ParseURL(rds.String())
	if err != nil {
		t.Fatal("cannot open C2 Redis")
	}
	rdb := redis.NewClient(opts)
	defer rdb.Close()
	clock := kernel.FixedClock(frozenNow)
	verifier := auth.NewVerifier([]byte(secret), auth.NewDBStore(pool, rdb), clock, nil)
	shadow := app.ShadowRoutes(pool, rdb, clock, stubAgent{}, "parity", verifier)
	if err := validateReadCoverage(answers, shadow.Handles); err != nil {
		t.Fatal(err)
	}
	pools := indexReadHopPools(answers)
	adminID, session := syntheticReadSession(t, pool, secret)
	token := "icp_" + uuid.NewString()
	sum := sha256.Sum256([]byte(token))
	id := uuid.NewString()
	operations := []string{"GET /api/regions", "GET /api/users/tags", "GET /api/nodes"}
	opJSON, err := json.Marshal(operations)
	if err != nil {
		t.Fatal("cannot encode token operations")
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO api_tokens(id,name,token_hash,scopes,operations,created_by_admin_id,last_used_at)
		VALUES ($1,'C2 access fixture',$2,'["regions:read","users:read"]'::jsonb,$3::jsonb,$4,$5)`,
		id, hex.EncodeToString(sum[:]), string(opJSON), adminID, frozenNow); err != nil {
		t.Fatal("cannot create synthetic limited token")
	}
	defer func() {
		if _, err := pool.Exec(t.Context(), "DELETE FROM api_tokens WHERE id=$1", id); err != nil {
			t.Error("cannot remove synthetic limited token")
		}
	}()

	type scenario struct {
		route, kind string
		request     readAccessRequest
		status      int
	}
	const credentialKinds = 3
	wantCases := credentialKinds * len(shadowReadRoutes)
	cases := make([]scenario, 0, wantCases)
	for _, route := range shadowReadRoutes {
		a := examples[route]
		selectedStatus := http.StatusForbidden
		if route == "GET /api/regions" || route == "GET /api/users/tags" {
			selectedStatus = http.StatusOK
		}
		cases = append(cases,
			scenario{route, "session", readAccessRequest{URL: a.URL, Cookie: session}, a.Status},
			scenario{route, "limited", readAccessRequest{URL: a.URL, Bearer: token}, selectedStatus},
			scenario{route, "anonymous", readAccessRequest{URL: a.URL}, http.StatusUnauthorized},
		)
	}
	requests := make([]readAccessRequest, 0, len(cases))
	for _, c := range cases {
		requests = append(requests, c.request)
	}
	input, err := json.Marshal(requests)
	if err != nil {
		t.Fatal("cannot encode access oracle requests")
	}
	helper, err := filepath.Abs("copy/read-access-oracle.ts")
	if err != nil {
		t.Fatal("cannot locate Fastify oracle")
	}
	proc := exec.CommandContext(t.Context(), "node", "--import", "tsx", helper)
	proc.Dir = backend
	proc.Env = []string{
		"ICESLAB_BACKEND=" + backend, "DATABASE_URL=" + dsn, "REDIS_URL=" + rds.String(), "JWT_SECRET=" + secret,
		"NODE_ENV=test", "LOG_LEVEL=fatal", "PUBLIC_URL=https://panel.example.test",
	}
	for _, key := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "TMPDIR", "USERPROFILE", "LOCALAPPDATA"} {
		if value, ok := os.LookupEnv(key); ok {
			proc.Env = append(proc.Env, key+"="+value)
		}
	}
	proc.Stdin = bytes.NewReader(input)
	result, err := proc.Output()
	if err != nil {
		t.Fatalf("Fastify access oracle failed: %v", err)
	}
	expected, err := decodeReadAnswers(result)
	if err != nil {
		t.Fatalf("invalid Fastify access oracle response: %v", err)
	}
	if len(cases) != wantCases || len(expected) != wantCases {
		t.Fatalf("access matrix requires %d cases and answers, got %d cases and %d answers", wantCases, len(cases), len(expected))
	}

	type tally struct{ total, statusEqual, wireEqual, bodyEqual int }
	tallies := map[string]tally{}
	for i, c := range cases {
		s := tallies[c.kind]
		s.total++
		req := httptest.NewRequest(http.MethodGet, c.request.URL, nil)
		if c.request.Cookie != "" {
			req.AddCookie(&http.Cookie{Name: "iceslab_auth", Value: c.request.Cookie})
		}
		if c.request.Bearer != "" {
			req.Header.Set("Authorization", "Bearer "+c.request.Bearer)
		}
		rec := httptest.NewRecorder()
		shadow.ServeHTTP(rec, req)
		want := expected[i]
		got, err := decodeReadBody(rec.Body.Bytes(), rec.Header().Get("Content-Type"))
		if err != nil {
			t.Errorf("invalid Go HTTP body for %s %s: %v", c.kind, c.route, err)
			continue
		}
		if rec.Code == want.Status {
			s.statusEqual++
			if rec.Body.String() == want.wireBody {
				s.wireEqual++
			}
		}
		fields := map[string]bool{}
		sets := readPassOrder(c.route, req.URL, pools)
		differs(normalise(want.Body, "body", sets), normalise(got, "body", sets), "body", fields)
		if len(fields) == 0 && rec.Code == want.Status {
			s.bodyEqual++
		}
		tallies[c.kind] = s
		if rec.Code != c.status || want.Status != c.status || len(fields) != 0 {
			t.Errorf("%s %s: Fastify %d, Go %d, expected %d, differing body paths=%v",
				c.kind, c.route, want.Status, rec.Code, c.status, keys(fields))
		}
	}
	for _, kind := range []string{"session", "limited", "anonymous"} {
		s := tallies[kind]
		if s.total != len(shadowReadRoutes) {
			t.Errorf("%s covered %d routes, want %d", kind, s.total, len(shadowReadRoutes))
		}
		t.Logf("%s: %d routes, status equal %d, status and wire body equal %d, status and JSON body equal %d",
			kind, s.total, s.statusEqual, s.wireEqual, s.bodyEqual)
	}
}
