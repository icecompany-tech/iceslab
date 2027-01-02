package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/alerts/webhooks"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

type nodeDeleteFixtureVerifier struct{}

func (nodeDeleteFixtureVerifier) Verify(_ context.Context, c auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	if c.Authorization == "Bearer admin" {
		return kernel.Principal{}, nil
	}
	return kernel.Principal{}, kernel.Refuse(auth.CodeUnauthorized, "Missing or invalid token")
}

// TestDeleteNodeConcurrent is opt-in and requires a fresh migrated loopback DB.
// It intentionally uses only synthetic rows and a loopback webhook destination.
func TestDeleteNodeConcurrent(t *testing.T) {
	dsn := os.Getenv("PANEL_NODE_DELETE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh migrated PANEL_NODE_DELETE_TEST_DATABASE_URL")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/iceslab_node_delete_test" {
		t.Fatal("requires loopback database iceslab_node_delete_test")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	q, err := webhooks.NewQueue(pool, settings.Notifications{WebhookURLs: []string{"http://127.0.0.1:9/node-delete"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("node-delete-test"))
	registerDeleteNode(authenticatedRoutes(api, nodeDeleteFixtureVerifier{}, httpjson.ParseBody), pool, q)
	node := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,'127.0.0.1','unknown',decode('00','hex'),now())`, node, "delete-"+node.String()[:8])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM nodes WHERE id=$1`, node) })
	path := "/api/nodes/" + node.String()
	statuses := make(chan int, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodDelete, path, nil)
			req.Header.Set("Authorization", "Bearer admin")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			statuses <- w.Code
		}()
	}
	wg.Wait()
	close(statuses)
	got := []int{}
	for code := range statuses {
		got = append(got, code)
	}
	firstDeleted := got[0] == http.StatusNoContent && got[1] == http.StatusNotFound
	secondDeleted := got[1] == http.StatusNoContent && got[0] == http.StatusNotFound
	if !firstDeleted && !secondDeleted {
		t.Fatalf("concurrent delete statuses = %v", got)
	}
	var deleted, jobs int
	if err := pool.QueryRow(ctx, `SELECT (deleted_at IS NOT NULL)::int,(SELECT count(*) FROM panel.river_job WHERE kind='node_deleted_notification' AND args->>'nodeId'=$1::text) FROM nodes WHERE id=$2`, node.String(), node).Scan(&deleted, &jobs); err != nil {
		t.Fatal(err)
	}
	if deleted != 1 || jobs != 1 {
		t.Fatalf("deleted=%d notification_jobs=%d", deleted, jobs)
	}
	rollbackNode := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,'127.0.0.1','unknown',decode('00','hex'),now())`, rollbackNode, "rollback-"+rollbackNode.String()[:8]); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = pool.Exec(context.Background(), `DELETE FROM nodes WHERE id=$1`, rollbackNode) }()
	mux2 := http.NewServeMux()
	api2 := humago.New(mux2, apiConfig("node-delete-rollback"))
	registerDeleteNode(authenticatedRoutes(api2, nodeDeleteFixtureVerifier{}, httpjson.ParseBody), pool, nil)
	req := httptest.NewRequest(http.MethodDelete, "/api/nodes/"+rollbackNode.String(), nil)
	req.Header.Set("Authorization", "Bearer admin")
	w := httptest.NewRecorder()
	mux2.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("rollback delete status=%d body=%s", w.Code, w.Body.String())
	}
	var stillLive bool
	if err := pool.QueryRow(ctx, `SELECT deleted_at IS NULL FROM nodes WHERE id=$1`, rollbackNode).Scan(&stillLive); err != nil {
		t.Fatal(err)
	}
	if !stillLive {
		t.Fatal("delete notification failure committed node deletion")
	}
}
