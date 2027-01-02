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
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
)

type cascadeDeleteEffects struct {
	queue  *membership.Queue
	calls  int
	failAt int
}

func (e *cascadeDeleteEffects) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	e.calls++
	if err := e.queue.EnqueueInboundSync(ctx, tx, id); err != nil {
		return err
	}
	if e.failAt > 0 && e.calls == e.failAt {
		return errors.New("fixture cascade delete enqueue failure")
	}
	return nil
}

func TestCascadeDeleteHTTPPostgresRollsBackSecondNode(t *testing.T) {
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
	if err := membership.Migrate(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := membership.NewQueue(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	effects := &cascadeDeleteEffects{queue: jobs}
	verifier := cascadeVerifier{actor: uuid.New()}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	protected := authenticatedRoutes(api, verifier, httpjson.ParseBody)
	registerCascadeWrites(protected, Parts{}, db, effects)

	a, b := uuid.New(), uuid.New()
	name := "delete-http-" + uuid.NewString()
	ids := []string{a.String(), b.String()}
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=ANY($1::text[])", []any{ids}},
			{"DELETE FROM admin_audit_events WHERE actor_id=$1", []any{verifier.actor}},
			{"DELETE FROM cascades WHERE name=$1", []any{name}},
			{"DELETE FROM admin_users WHERE id=$1", []any{verifier.actor}},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{a, b}}},
		} {
			if _, err := db.Exec(clean, stmt.sql, stmt.args...); err != nil {
				t.Errorf("fixture cleanup failed: %v", err)
			}
		}
	}()
	if _, err := db.Exec(ctx, "INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'fixture',now())", verifier.actor, "cascade-delete-"+verifier.actor.String()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{a, b} {
		if _, err := db.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$2,'fixture',now())", id, id.String()+".test"); err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`{"name":%q,"enabled":false,"positions":[{"position":0,"nodeIds":[%q],"entryProtocol":"xray","linkProtocol":"vless"}],"directions":[{"nodeIds":[%q]}]}`, name, a, b)
	request := func(method, path, token, payload string, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		reply := httptest.NewRecorder()
		mux.ServeHTTP(reply, r)
		if reply.Code != want {
			t.Fatalf("%s %s returned %d, want %d", method, path, reply.Code, want)
		}
		return reply.Body.Bytes()
	}
	createdBody := request(http.MethodPost, "/api/cascades", "write", body, http.StatusCreated)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createdBody, &created); err != nil || created.ID == "" {
		t.Fatalf("created cascade id missing (response bytes=%d)", len(createdBody))
	}

	var beforeRev [2]int64
	var beforeJobs [2]int
	for i, id := range []uuid.UUID{a, b} {
		if err := db.QueryRow(ctx, "SELECT desired_revision FROM nodes WHERE id=$1", id).Scan(&beforeRev[i]); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", id.String()).Scan(&beforeJobs[i]); err != nil {
			t.Fatal(err)
		}
	}

	effects.calls, effects.failAt = 0, 2
	request(http.MethodDelete, "/api/cascades/"+created.ID, "selected", "", http.StatusInternalServerError)
	var cascadeCount int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascades WHERE id=$1", created.ID).Scan(&cascadeCount); err != nil || cascadeCount != 1 {
		t.Fatalf("failed delete removed cascade: count=%d err=%v", cascadeCount, err)
	}
	for i, id := range []uuid.UUID{a, b} {
		var rev int64
		var jobsNow int
		if err := db.QueryRow(ctx, "SELECT desired_revision FROM nodes WHERE id=$1", id).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", id.String()).Scan(&jobsNow); err != nil {
			t.Fatal(err)
		}
		if rev != beforeRev[i] || jobsNow != beforeJobs[i] {
			t.Fatalf("failed delete was not atomic for node %s: revision %d/%d jobs %d/%d", id, rev, beforeRev[i], jobsNow, beforeJobs[i])
		}
	}

	effects.calls, effects.failAt = 0, 0
	request(http.MethodDelete, "/api/cascades/"+created.ID, "selected", "", http.StatusNoContent)
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascades WHERE id=$1", created.ID).Scan(&cascadeCount); err != nil || cascadeCount != 0 {
		t.Fatalf("successful delete left cascade: count=%d err=%v", cascadeCount, err)
	}
	for i, id := range []uuid.UUID{a, b} {
		var rev int64
		var jobsNow int
		if err := db.QueryRow(ctx, "SELECT desired_revision FROM nodes WHERE id=$1", id).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", id.String()).Scan(&jobsNow); err != nil {
			t.Fatal(err)
		}
		if rev != beforeRev[i]+1 || jobsNow != beforeJobs[i]+1 {
			t.Fatalf("successful delete did not schedule one sync for node %s: revision %d/%d jobs %d/%d", id, rev, beforeRev[i]+1, jobsNow, beforeJobs[i]+1)
		}
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascade_positions WHERE cascade_id=$1", created.ID).Scan(&cascadeCount); err != nil || cascadeCount != 0 {
		t.Fatalf("cascade positions survived delete: %d", cascadeCount)
	}
	request(http.MethodDelete, "/api/cascades/"+created.ID, "selected", "", http.StatusNotFound)
}
