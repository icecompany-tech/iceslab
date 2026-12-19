package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
)

func TestCascadeDeleteHTTPPostgresRejectsPolicyReference(t *testing.T) {
	dsn := os.Getenv("PANEL_CASCADE_HTTP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PANEL_CASCADE_HTTP_TEST_DATABASE_URL to an isolated migrated PostgreSQL database")
	}
	if !cascadeFixtureAllowed(dsn) {
		t.Fatal("requires dedicated loopback iceslab_cascade_http_test")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open test database")
	}
	defer db.Close()
	var fresh bool
	if err := db.QueryRow(ctx, `SELECT current_database()='iceslab_cascade_http_test' AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM cascades) AND NOT EXISTS(SELECT FROM admin_users)`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected empty migrated cascade fixture")
	}

	actor, cascadeID, directionID, policyID, ruleID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	name := "policy-delete-" + cascadeID.String()
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM node_policy_rules WHERE id=$1", []any{ruleID}},
			{"DELETE FROM node_policies WHERE id=$1", []any{policyID}},
			{"DELETE FROM cascades WHERE id=$1", []any{cascadeID}},
			{"DELETE FROM admin_audit_events WHERE actor_id=$1", []any{actor}},
			{"DELETE FROM admin_users WHERE id=$1", []any{actor}},
		} {
			if _, err := db.Exec(clean, stmt.sql, stmt.args...); err != nil {
				t.Errorf("fixture cleanup failed: %v", err)
			}
		}
	}()
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'fixture',now())", []any{actor, "cascade-policy-" + actor.String()}},
		{"INSERT INTO cascades(id,name,enabled,mode,updated_at) VALUES($1,$2,false,'chain',now())", []any{cascadeID, name}},
		{"INSERT INTO cascade_directions(id,cascade_id,tag,link_protocol) VALUES($1,$2,1,'vless')", []any{directionID, cascadeID}},
		{"INSERT INTO node_policies(id,name,updated_at) VALUES($1,$2,now())", []any{policyID, "policy-" + policyID.String()}},
		{"INSERT INTO node_policy_rules(id,policy_id,position,action_kind,action_direction_id,updated_at) VALUES($1,$2,0,'cascade',$3,now())", []any{ruleID, policyID, directionID}},
	} {
		if _, err := db.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}

	verifier := cascadeVerifier{actor: actor}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	protected := authenticatedRoutes(api, verifier, httpjson.ParseBody)
	cascades.RegisterDelete(protected, cascades.NewDeleteWriter(db, nil))
	req := httptest.NewRequest(http.MethodDelete, "/api/cascades/"+cascadeID.String(), strings.NewReader(""))
	req.Header.Set("Authorization", "Bearer selected")
	req.Header.Set("Content-Type", "application/json")
	reply := httptest.NewRecorder()
	mux.ServeHTTP(reply, req)
	if reply.Code != http.StatusConflict {
		t.Fatalf("DELETE returned %d, want 409", reply.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(reply.Body.Bytes(), &body); err != nil || body["error"] != "DIRECTION_IN_USE_BY_POLICY" {
		t.Fatalf("unexpected refusal body shape")
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascades WHERE id=$1", cascadeID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("policy refusal removed cascade: count=%d err=%v", count, err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("policy refusal queued work: count=%d err=%v", count, err)
	}
}
