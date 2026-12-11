package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
)

type cascadeVerifier struct{ actor uuid.UUID }

func (v cascadeVerifier) Verify(_ context.Context, c auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	p := kernel.Principal{AdminID: v.actor.String(), AdminLabel: "fixture"}
	switch c.Authorization {
	case "Bearer session":
	case "Bearer write":
		p.Token = &kernel.TokenGrant{Name: "fixture", Scopes: []string{"cascades:write"}}
	case "Bearer read":
		p.Token = &kernel.TokenGrant{Scopes: []string{"cascades:read"}}
	case "Bearer selected":
		p.Token = &kernel.TokenGrant{Scopes: []string{"*"}, Operations: []string{"DELETE /api/cascades/:id"}}
	default:
		return kernel.Principal{}, kernel.Refuse(auth.CodeUnauthorized, "Missing or invalid token")
	}
	return p, nil
}

type cascadeQueue struct {
	*membership.Queue
	fail bool
}

func (q *cascadeQueue) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := q.Queue.EnqueueInboundSync(ctx, tx, id); err != nil {
		return err
	}
	if q.fail {
		return errors.New("injected after River insert")
	}
	return nil
}

func TestCascadeCreateHTTPPostgres(t *testing.T) {
	dsn := os.Getenv("PANEL_CASCADE_HTTP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PANEL_CASCADE_HTTP_TEST_DATABASE_URL to an isolated migrated PostgreSQL database")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("invalid fixture database URL")
	}
	defer db.Close()
	if err := membership.Migrate(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := membership.NewQueue(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	effects := &cascadeQueue{Queue: jobs, fail: true}
	verifier := cascadeVerifier{actor: uuid.New()}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	registerCascadeWrites(authenticatedRoutes(api, verifier, httpjson.ParseBody), Parts{}, db, effects)

	name := "http-" + uuid.NewString()
	a, b := uuid.New(), uuid.New()
	nodeIDs := []string{a.String(), b.String()}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Errorf("fixture SQL: %v", err)
		}
	}
	defer func() {
		exec("DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=ANY($1::text[])", nodeIDs)
		exec("DELETE FROM admin_audit_events WHERE actor_id=$1 AND action='cascade.create'", verifier.actor)
		exec("DELETE FROM admin_users WHERE id=$1", verifier.actor)
		exec("DELETE FROM cascades WHERE name=$1", name)
		exec("DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{a, b})
	}()
	exec("INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'fixture',now())", verifier.actor, "cascade-fixture-"+verifier.actor.String())
	for _, id := range []uuid.UUID{a, b} {
		exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$2,'fixture',now())", id, id.String()+".test")
	}
	body := fmt.Sprintf(`{"name":%q,"enabled":false,"positions":[{"position":0,"nodeIds":[%q],"entryProtocol":"xray","linkProtocol":"vless"}],"directions":[{"nodeIds":[%q]}]}`, name, a, b)
	post := func(token, payload string, wantStatus int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/cascades", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		reply := httptest.NewRecorder()
		mux.ServeHTTP(reply, r)
		if reply.Code != wantStatus {
			t.Fatalf("POST as %q returned %d (%s), want %d", token, reply.Code, reply.Body.String(), wantStatus)
		}
		var response map[string]any
		if err := json.Unmarshal(reply.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	count := func(want int, query string, args ...any) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, query, args...).Scan(&n); err != nil || n != want {
			t.Fatalf("count = %d, want %d: %v", n, want, err)
		}
	}
	const jobCount = "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=ANY($1::text[])"
	post("", body, 401)
	post("read", body, 403)
	post("selected", body, 403)
	bad := post("session", `{"enabled":null}`, 400)
	if bad["error"] != "VALIDATION_ERROR" {
		t.Fatalf("invalid body returned %v", bad)
	}
	count(0, "SELECT count(*) FROM admin_audit_events WHERE actor_id=$1", verifier.actor)
	missingID := uuid.NewString()
	withPolicy := strings.Replace(body, `"enabled":false`, fmt.Sprintf(`"enabled":false,"entryPolicyId":%q`, missingID), 1)
	if refused := post("session", withPolicy, 400); refused["error"] != "ENTRY_POLICY_NOT_FOUND" || refused["policyId"] != missingID {
		t.Fatalf("missing entry policy response %v", refused)
	}
	withOutbound := strings.Replace(body, fmt.Sprintf(`"directions":[{"nodeIds":[%q]}]`, b), fmt.Sprintf(`"directions":[{"outboundId":%q}]`, missingID), 1)
	if refused := post("session", withOutbound, 400); refused["error"] != "NAMED_OUTBOUND_NOT_FOUND" || refused["outboundId"] != missingID {
		t.Fatalf("missing named outbound response %v", refused)
	}
	post("write", body, 500)
	count(0, "SELECT count(*) FROM cascades WHERE name=$1", name)
	count(0, jobCount, nodeIDs)
	count(0, "SELECT coalesce(sum(desired_revision),0) FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{a, b})

	effects.fail = false
	created := post("write", body, 201)
	if created["name"] != name || created["enabled"] != false || created["id"] == nil {
		t.Fatalf("unexpected created cascade identity")
	}
	for field, want := range map[string]int{"hops": 2, "positions": 1, "directions": 1, "tunnels": 0} {
		if rows, ok := created[field].([]any); !ok || len(rows) != want {
			t.Fatalf("expected %d %s in created DTO", want, field)
		}
	}
	count(2, jobCount, nodeIDs)
	count(1, `SELECT count(*) FROM admin_audit_events WHERE actor_id=$1 AND target_id=$2 AND outcome='ok' AND actor_kind='api_token' AND detail='{"directions":1,"nodes":2}'::jsonb`, verifier.actor, created["id"])
	if duplicate := post("session", body, 409); duplicate["error"] != "CONFLICT" {
		t.Fatalf("duplicate response %v", duplicate)
	}
	count(2, jobCount, nodeIDs)
	count(1, "SELECT count(*) FROM admin_audit_events WHERE actor_id=$1 AND outcome='refused' AND target_id IS NULL AND refusal='CONFLICT'", verifier.actor)
	count(1, "SELECT count(*) FROM admin_audit_events WHERE actor_id=$1 AND outcome='failed' AND target_id IS NULL", verifier.actor)
}
