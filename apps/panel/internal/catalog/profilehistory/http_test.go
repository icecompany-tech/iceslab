package profilehistory

import (
	"bytes"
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
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func fixture(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated migrated PANEL_TEST_DATABASE_URL required")
	}
	ctx := t.Context()
	master, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("fixture pool unavailable")
	}
	t.Cleanup(master.Close)
	schema := "profilehistory_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	q := pgx.Identifier{schema}.Sanitize()
	if _, e = master.Exec(ctx, "CREATE SCHEMA "+q); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		_, e := master.Exec(context.Background(), "DROP SCHEMA "+q+" CASCADE")
		if e != nil {
			t.Error(e)
		}
	})
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal("fixture pool unavailable")
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(pool.Close)
	for _, table := range []string{"profiles", "profile_revisions"} {
		if _, e = pool.Exec(ctx, "CREATE TABLE "+table+" (LIKE public."+table+" INCLUDING ALL)"); e != nil {
			t.Fatal(e)
		}
	}
	b, e := os.ReadFile("testdata/fixture.sql")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, string(b)); e != nil {
		t.Fatal(e)
	}
	return New(pool)
}
func TestProfileHistoryAgainstFastify(t *testing.T) {
	s := fixture(t)
	cfg := huma.DefaultConfig("fixture", "1")
	cfg.CreateHooks = nil
	mux := http.NewServeMux()
	RegisterReads(humago.New(mux, cfg), s)
	get := func(route string, want int) any {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", route, nil))
		if w.Code != want {
			t.Fatalf("%s: wanted %d, got %d: %s", route, want, w.Code, w.Body.String())
		}
		if bytes.Contains(w.Body.Bytes(), []byte("excluded-fixture-value")) {
			t.Fatal("live config was exposed")
		}
		var o any
		if e := json.Unmarshal(w.Body.Bytes(), &o); e != nil {
			t.Fatal(e)
		}
		return o
	}
	root := func(tail string) string {
		return "/api/profiles/ca145111-0000-4000-8000-00000000000" + tail + "/revisions"
	}
	a, b, c := root("1"), root("2"), root("3")
	expected, e := os.ReadFile("testdata/fastify.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []any
	if e = json.Unmarshal(expected, &cases); e != nil {
		t.Fatal(e)
	}
	for i, path := range []string{a, a + "?before=1", a + "/1/diff", b, b + "?before=0x3", b + "/1/diff", b + "/32/diff", c} {
		if !reflect.DeepEqual(get(path, 200), cases[i]) {
			t.Fatalf("Fastify response differs for %s", path)
		}
	}
	for _, path := range []string{a + "/2/diff", b + "/33/diff", c + "/32/diff", root("4"), root("4") + "/1/diff"} {
		o := get(path, 404).(map[string]any)
		if len(o) != 1 || o["error"] != "PROFILE_REVISION_NOT_FOUND" {
			t.Fatal("wrong not found response", o)
		}
	}
	for _, path := range []string{b + "?before=", b + "?before=1&before=2", b + "/2147483648/diff", b + "/0/diff"} {
		o := get(path, 400).(map[string]any)
		if len(o["issues"].([]any)) != 1 {
			t.Fatal("wrong parameter diagnostics")
		}
	}
	if len(get("/api/profiles/invalid/revisions/0/diff", 400).(map[string]any)["issues"].([]any)) != 2 {
		t.Fatal("missing combined parameter issues")
	}
}
