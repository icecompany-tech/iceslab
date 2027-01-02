package regions_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/regions"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestRegionWritesOnPostgres(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("regions", "test")
	cfg.CreateHooks = nil
	api := humago.New(mux, cfg)
	api.UseMiddleware(httpjson.ParseBody)
	regions.RegisterWrites(api, fleet.NewRegions(pool))
	call := func(method, path, body string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		if status == http.StatusNoContent {
			if w.Body.Len() != 0 {
				t.Fatal("DELETE returned a body")
			}
			return nil
		}
		var result map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	short := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	name, code := "Region "+short, "R"+short
	created := call("POST", regions.ListPath, `{"name":"`+name+`","code":"`+code+`","nodeCount":7}`, 201)
	id := uuid.MustParse(created["id"].(string))
	node := uuid.New()
	cleanup := func(query string, arg uuid.UUID) {
		t.Helper()
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), query, arg); err != nil {
				t.Error(err)
			}
		})
	}
	cleanup("DELETE FROM regions WHERE id=$1", id)
	path := regions.ListPath + "/" + id.String()
	if len(created) != 5 || created["createdAt"] != created["updatedAt"] || created["name"] != name || created["code"] != code {
		t.Fatalf("creation response %+v", created)
	}
	for _, empty := range []string{"{}", `{"unknown":"discard me"}`} {
		if got := call("PUT", path, empty, 200); !reflect.DeepEqual(created, got) {
			t.Fatal("empty update changed a field")
		}
	}
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE regions SET updated_at='2000-04-01T01:02:03.456789Z' WHERE id=$1", id)
	got := call("PUT", path, `{"code":"`+code+`"}`, 200)
	if got["updatedAt"] == "2000-04-01T01:02:03.456Z" || got["name"] != name || got["createdAt"] != created["createdAt"] {
		t.Fatal("explicit update lost stored fields or timestamp")
	}
	for _, tc := range []struct{ body, field, value string }{
		{`{"name":"` + name + `","code":"X` + short + `"}`, "name", name}, {`{"name":"different ` + short + `","code":"` + code + `"}`, "code", code},
	} {
		got := call("POST", regions.ListPath, tc.body, 409)
		if got["field"] != tc.field || got["message"] != "Region "+tc.field+" \""+tc.value+"\" is already taken" {
			t.Fatalf("wrong conflict: %+v", got)
		}
	}
	for _, tc := range []struct {
		method, path, body string
		count              int
	}{
		{"POST", regions.ListPath, "{}", 2}, {"PUT", path, `{"name":null,"code":[]}`, 2},
		{"PUT", path, `{"name":"` + strings.Repeat("😀", 65) + `"}`, 1}, {"POST", regions.ListPath, "", 1},
		{"PUT", regions.ListPath + "/bad", "`invalid`", 0}, {"PUT", regions.ListPath + "/bad", "[]", 1},
	} {
		got := call(tc.method, tc.path, tc.body, 400)
		if tc.count == 0 {
			if got["error"] != "REQUEST_REJECTED" {
				t.Fatalf("body parse before id: %+v", got)
			}
			continue
		}
		issues, ok := got["issues"].([]any)
		if !ok || len(issues) != tc.count {
			t.Fatalf("unexpected issues %+v", got)
		}
	}
	exec("INSERT INTO nodes (id,name,address,region_id,heartbeat_secret,updated_at) VALUES ($1,$2,'192.0.2.1',$3,'test',now())", node, "region-test-"+short, id)
	cleanup("DELETE FROM nodes WHERE id=$1", node)
	call("DELETE", path, "", 204)
	var unbound bool
	if err := pool.QueryRow(ctx, "SELECT region_id IS NULL FROM nodes WHERE id=$1", node).Scan(&unbound); err != nil || !unbound {
		t.Fatalf("foreign key release: %v, %v", unbound, err)
	}
	for _, method := range []string{"DELETE", "PUT"} {
		body := ""
		if method == "PUT" {
			body = "{}"
		}
		got := call(method, path, body, 404)
		if !reflect.DeepEqual(got, map[string]any{"error": "NOT_FOUND"}) {
			t.Fatalf("unexpected missing body %+v", got)
		}
	}
}
