package parity_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	np "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/nodepolicies"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type policyEffects struct {
	q    *membership.Queue
	fail bool
}

func (e *policyEffects) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := e.q.EnqueueInboundSync(ctx, tx, id); err != nil {
		return err
	}
	if e.fail {
		return errors.New("synthetic failure after job insertion")
	}
	return nil
}
func (e *policyEffects) RecordNodePolicyAudit(ctx context.Context, tx pgx.Tx, a np.Audit) error {
	return journal.NewWriter(tx, nil, kernel.SystemClock{}, nil).Record(ctx, journal.Entry{Action: a.Action, Actor: journal.Party{Kind: "admin", Label: "fixture"}, Target: journal.Party{Kind: "node_policy", ID: a.ID, Label: a.Label}, Outcome: a.Outcome, Refusal: a.Refusal, Detail: a.Detail})
}
func TestNodePolicyWriteAuthorization(t *testing.T) {
	cases := []struct {
		verb        string
		scopes, ops []string
		ok          bool
	}{{"POST", []string{"node-policies:write"}, nil, true}, {"PUT", []string{"node-policies:read"}, nil, false}, {"POST", []string{"node-policies:write"}, []string{"POST /api/node-policies"}, false}, {"PUT", []string{"node-policies:write"}, []string{"PUT /api/node-policies/:id"}, false}, {"DELETE", []string{"node-policies:write"}, []string{"DELETE /api/node-policies/:id"}, true}, {"DELETE", []string{"node-policies:write"}, []string{}, false}}
	for _, tc := range cases {
		p := "/api/node-policies"
		if tc.verb != "POST" {
			p += "/:id"
		}
		_, ref := auth.AuthorizeRoute(kernel.Principal{Token: &kernel.TokenGrant{Scopes: tc.scopes, Operations: tc.ops}}, tc.verb, p)
		if (ref == nil) != tc.ok {
			t.Fatalf("authorization %+v: %v", tc, ref)
		}
	}
}
func TestNodePolicyWriteHTTP(t *testing.T) {
	dsn := os.Getenv("ICESLAB_NODE_POLICY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated iceslab_node_policy_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_node_policy_test" || u.RawQuery != "" {
		t.Fatal("expected isolated loopback iceslab_node_policy_test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "panel-backend", "prisma", "migrations")), logger); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	q, err := membership.NewQueue(pool, logger)
	if err != nil {
		t.Fatal(err)
	}
	effects := &policyEffects{q: q}
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	api.UseMiddleware(httpjson.ParseBody)
	np.RegisterWrites(api, np.NewWriter(pool, effects))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	scalar := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	req := func(m, p, b string, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(m, p, strings.NewReader(b))
		if b != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", m, p, w.Code, want, w.Body.String())
		}
		var v map[string]any
		if w.Body.Len() > 0 {
			if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
	const base = "/api/node-policies"
	tag := uuid.NewString()
	req("POST", base, `{"name":"","rules":[{"match":{"port":"100-1","ip":["full:example.com"]},"action":{"kind":"cascade"}}]}`, 400)
	missing := uuid.NewString()
	req("POST", base, fmt.Sprintf(`{"name":"%s","rules":[{"action":{"kind":"cascade","directionId":"%s"}}]}`, tag, missing), 400)
	p := req("POST", base, fmt.Sprintf(`{"name":"%s","description":"old","rules":[{"match":{"domain":["domain:example.com"]},"action":{"kind":"direct"}}]}`, tag), 201)
	pid := p["id"].(string)
	item := base + "/" + pid
	defer func() { _, _ = pool.Exec(ctx, "DELETE FROM node_policies WHERE id=$1", pid) }()
	if n := len(p["rules"].([]any)); n != 1 {
		t.Fatal("missing rule")
	}
	first := p["rules"].([]any)[0].(map[string]any)["id"].(string)
	if p["nodeCount"] != float64(0) {
		t.Fatal("creation count")
	}
	req("POST", base, fmt.Sprintf(`{"name":"%s"}`, tag), 409)
	req("PUT", base+"/"+uuid.NewString(), `{}`, 404)
	n1, n2, n3, c, d := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	defer func() {
		_, _ = pool.Exec(ctx, "DELETE FROM cascades WHERE id=$1", c)
		_, _ = pool.Exec(ctx, "DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{n1, n2, n3})
	}()
	for i, n := range []uuid.UUID{n1, n2, n3} {
		exec(`INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())`, n, n.String(), fmt.Sprintf("test-%d-%s.invalid", i, tag))
	}
	exec("UPDATE nodes SET policy_id=$2 WHERE id=$1", n1, pid)
	exec("INSERT INTO cascades(id,name,updated_at) VALUES($1,$2,now())", c, c.String())
	exec("INSERT INTO cascade_directions(id,cascade_id,tag,country_code) VALUES($1,$2,9,'DE')", d, c)
	rev := func() int { return scalar("SELECT desired_revision FROM nodes WHERE id=$1", n1) }
	refusal := req("PUT", item, `{"rules":[{"action":{"kind":"warp"}}]}`, 409)
	if refusal["error"] != "POLICY_DOES_NOT_FIT_NODE" || rev() != 0 || scalar("SELECT count(*) FROM node_policy_rules WHERE id=$1", first) != 1 {
		t.Fatal("failed fit mutated policy", refusal)
	}
	cas := fmt.Sprintf(`{"rules":[{"id":"%s","match":{"port":"443,1000-1002","protocol":["tls"],"network":"tcp"},"action":{"kind":"cascade","directionId":"%s"}}]}`, first, d)
	req("PUT", item, cas, 409)
	link := func(to uuid.UUID, port int) {
		exec("INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port) VALUES(gen_random_uuid(),$1,$2,$3,9,'vless','{}',$4)", c, n1, to, port)
	}
	link(n2, 10443)
	saved := req("PUT", item, cas, 200)
	rule := saved["rules"].([]any)[0].(map[string]any)
	newID := rule["id"].(string)
	if newID == first || rule["action"].(map[string]any)["directionId"] != d.String() || rev() != 1 {
		t.Fatal("edited rules/revision incorrect")
	}
	link(n3, 10444)
	req("PUT", item, cas, 409)
	if rev() != 1 {
		t.Fatal("ambiguous route queued")
	}
	req("PUT", item, `{"description":null,"rules":[{"enabled":false,"action":{"kind":"warp"}}]}`, 200)
	get := req("PUT", item, `{}`, 200)
	if get["description"] != nil || len(get["rules"].([]any)) != 1 || rev() != 3 {
		t.Fatal("null/omitted behavior")
	}
	effects.fail = true
	req("PUT", item, `{"name":"rollback-test","rules":[]}`, 500)
	effects.fail = false
	if rev() != 3 || scalar("SELECT count(*) FROM node_policies WHERE id=$1 AND name=$2", pid, tag) != 1 {
		t.Fatal("effect failure escaped transaction")
	}
	if v := req("PUT", item, `{"rules":[]}`, 200); len(v["rules"].([]any)) != 0 || rev() != 4 {
		t.Fatal("clear failed")
	}
	req("DELETE", item, "", 204)
	req("DELETE", item, "", 404)
	if rev() != 5 || scalar("SELECT count(*) FROM nodes WHERE id=$1 AND policy_id IS NULL", n1) != 1 {
		t.Fatal("delete did not detach and schedule")
	}
	if scalar("SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", n1.String()) != 5 {
		t.Fatal("unexpected job fanout")
	}
	if scalar("SELECT count(*) FROM admin_audit_events WHERE target_id=$1 AND outcome='ok'", pid) != 6 {
		t.Fatal("unexpected successful audit rows")
	}
	if scalar("SELECT count(*) FROM admin_audit_events WHERE target_id=$1 AND outcome='refused' AND refusal='POLICY_DOES_NOT_FIT_NODE'", pid) != 3 {
		t.Fatal("missing fit refusals")
	}

	// Two operators race to create the same active name. PostgreSQL admits exactly
	// one complete policy; the other operation records its refusal.
	raceName := uuid.NewString()
	start := make(chan struct{})
	results := make(chan int, 2)
	for range 2 {
		go func() {
			<-start
			r := httptest.NewRequest("POST", base, strings.NewReader(fmt.Sprintf(`{"name":"%s"}`, raceName)))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			results <- w.Code
		}()
	}
	close(start)
	one, two := <-results, <-results
	if !(one == 201 && two == 409 || one == 409 && two == 201) {
		t.Fatalf("racing create: %d %d", one, two)
	}
	if scalar("SELECT count(*) FROM node_policies WHERE name=$1", raceName) != 1 {
		t.Fatal("race lost the committed row")
	}
	exec("DELETE FROM node_policies WHERE name=$1", raceName)

}
