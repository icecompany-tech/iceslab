package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/jackc/pgx/v5/pgxpool"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

type geoFixtureVerifier struct{}

func (geoFixtureVerifier) Verify(ctx context.Context, c auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	p := kernel.Principal{}
	switch c.Authorization {
	case "Bearer admin":
	case "Bearer read":
		p.Token = &kernel.TokenGrant{Scopes: []string{"geo-sets:read"}}
	case "Bearer selected":
		p.Token = &kernel.TokenGrant{Scopes: []string{"geo-sets:write"}, Operations: []string{"DELETE /api/geo-sets/:id"}}
	default:
		return p, kernel.Refuse(auth.CodeUnauthorized, "Missing or invalid token")
	}
	return p, nil
}
func TestRegisteredGeoWriteScopesPinsAndJobs(t *testing.T) {
	dsn := os.Getenv("PANEL_GEO_WRITE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated migrated PostgreSQL required")
	}
	ctx := t.Context()
	pool, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("invalid test DB")
	}
	defer pool.Close()
	jobs, e := membership.NewQueue(pool, nil)
	if e != nil {
		t.Fatal(e)
	}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	registerGeoWrites(authenticatedRoutes(api, geoFixtureVerifier{}, httpjson.ParseBody), authenticatedRoutes(api, geoFixtureVerifier{}, nil), pool, &operatorWriters{nodes: jobs})
	run := func(method, path, token, ct string, b []byte, status int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, "/api/geo-sets"+path, bytes.NewReader(b))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: %d (%s)", method, path, w.Code, w.Body.String())
		}
		v := map[string]any{}
		if w.Body.Len() > 0 {
			_ = json.Unmarshal(w.Body.Bytes(), &v)
		}
		return v
	}
	for _, x := range []struct{ m, p string }{{"POST", ""}, {"POST", "/upload"}, {"PUT", "/invalid/file"}, {"PATCH", "/invalid"}, {"POST", "/invalid/refresh"}, {"DELETE", "/invalid"}, {"POST", "/invalid/rollout"}} {
		run(x.m, x.p, "", "application/json", nil, 401)
		run(x.m, x.p, "read", "application/json", nil, 403)
		want := 403
		if x.m == "DELETE" {
			want = 400
		}
		run(x.m, x.p, "selected", "application/json", nil, want)
	}
	name := "geo-" + uuid.NewString()[:8]
	node, policy := uuid.New(), uuid.New()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("name", name)
	_ = mw.WriteField("kind", "geosite")
	f, _ := mw.CreateFormFile("file", "fixture.json")
	_, _ = f.Write([]byte(`{"version":2,"rules":[{"domain":"example.test"}]}`))
	_ = mw.Close()
	s := run("POST", "/upload", "admin", mw.FormDataContentType(), body.Bytes(), 202)
	set := s["id"].(string)
	current := s["current"].(map[string]any)
	v := current["version"].(string)
	exec := func(q string, a ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, q, a...); e != nil {
			t.Fatal(e)
		}
	}
	defer func() {
		_, _ = pool.Exec(ctx, "DELETE FROM nodes WHERE id=$1", node)
		_, _ = pool.Exec(ctx, "DELETE FROM node_policies WHERE id=$1", policy)
		_, _ = pool.Exec(ctx, "DELETE FROM geo_sets WHERE id=$1", set)
	}()
	exec("INSERT INTO node_policies(id,name,updated_at) VALUES($1,$2,now())", policy, name)
	exec("INSERT INTO node_policy_rules(id,policy_id,position,match_domain,action_kind,updated_at) VALUES($1,$2,0,$3,'block',now())", uuid.New(), policy, []string{"ext:" + name + ":" + name})
	exec("INSERT INTO nodes(id,name,address,heartbeat_secret,policy_id,updated_at) VALUES($1,$2,$2,decode('00','hex'),$3,now())", node, name, policy)
	path := "/" + set
	res := run("DELETE", path, "selected", "", nil, 409)
	if res["error"] != "GEO_SET_IN_USE" {
		t.Fatal(res)
	}
	before := func() (int, int) {
		var pins, n int
		e := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM node_geo_pins WHERE node_id=$1::uuid AND geo_set_id=$2),(SELECT count(*) FROM panel.river_job WHERE args->>'nodeId'=$1::text AND kind='apply_node_inbounds')`, node.String(), set).Scan(&pins, &n)
		if e != nil {
			t.Fatal(e)
		}
		return pins, n
	}
	roll := func(version string, status int) map[string]any {
		return run("POST", path+"/rollout", "admin", "application/json", fmt.Appendf(nil, `{"version":"%s"}`, version), status)
	}
	roll("stale", 409)
	if a, b := before(); a != 0 || b != 0 {
		t.Fatal("stale rollout mutated pins or jobs")
	}
	r := roll(v, 202)
	if r["nodes"] != float64(1) {
		t.Fatal(r)
	}
	if a, b := before(); a != 1 || b != 1 {
		t.Fatalf("pins / real River tasks: %d/%d", a, b)
	}
	exec("DELETE FROM node_policies WHERE id=$1", policy)
	run("DELETE", path, "selected", "", nil, 204)

}
