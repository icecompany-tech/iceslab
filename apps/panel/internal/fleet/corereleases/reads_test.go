package corereleases

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func coreFixture(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires synthetic migrated PostgreSQL")
	}
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil || cfg.ConnConfig.Host != "127.0.0.1" {
		t.Fatal("loopback postgres fixture required")
	}
	ctx := t.Context()
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("fixture database")
	}
	t.Cleanup(db.Close)
	schema := "catalog_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	n := pgx.Identifier{schema}.Sanitize()
	if _, e = db.Exec(ctx, "CREATE SCHEMA "+n); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if _, e := db.Exec(context.Background(), "DROP SCHEMA "+n+" CASCADE"); e != nil {
			t.Error(e)
		}
	})
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	q, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal("fixture store")
	}
	t.Cleanup(q.Close)
	for _, table := range []string{"core_catalog_entries", "xray_catalog_policies", "xray_catalog_versions", "core_release_sources", "catalog_releases", "nodes"} {
		if _, e = q.Exec(ctx, "CREATE TABLE "+table+" (LIKE public."+table+" INCLUDING ALL)"); e != nil {
			t.Fatal(e)
		}
	}
	f, e := os.ReadFile("testdata/fixture.sql")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = q.Exec(ctx, string(f)); e != nil {
		t.Fatal(e)
	}
	return New(q)
}
func coreMux(s *Store) (*http.ServeMux, huma.API) {
	cfg := huma.DefaultConfig("fixture", "1")
	cfg.CreateHooks = nil
	m := http.NewServeMux()
	a := humago.New(m, cfg)
	RegisterReads(a, a, s)
	return m, a
}
func TestCatalogReadsAgainstFastify(t *testing.T) {
	m, _ := coreMux(coreFixture(t))
	b, e := os.ReadFile("testdata/fastify.json")
	if e != nil {
		t.Fatal(e)
	}
	var known map[string]any
	if e = json.Unmarshal(b, &known); e != nil {
		t.Fatal(e)
	}
	paths := make([]string, 0, len(known))
	for p := range known {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		t.Run(p, func(t *testing.T) {
			w := httptest.NewRecorder()
			m.ServeHTTP(w, httptest.NewRequest("GET", base+p, nil))
			if w.Code != 200 {
				t.Fatalf("status %d", w.Code)
			}
			var got any
			if e := json.Unmarshal(w.Body.Bytes(), &got); e != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(got, known[p]) {
				t.Errorf("Fastify mismatch at %s", difference(got, known[p], "body"))
			}
		})
	}
	for p, want := range map[string]string{"?lang=x": "lang", "?lang=en&lang=ru": "lang", "/unknown": "catalogId", "/xray/recipe": "engine", "/xray/choices?arch=x": "arch", "/xray/choices?includeSources=foo": "includeSources"} {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", base+p, nil))
		if w.Code != 400 || !bytes.Contains(w.Body.Bytes(), []byte(`"message":"`+want+`"`)) {
			t.Errorf("invalid %s got %d", p, w.Code)
		}
	}
}
func difference(a, b any, p string) string {
	switch v := b.(type) {
	case map[string]any:
		x, ok := a.(map[string]any)
		if !ok {
			return p
		}
		for k, n := range v {
			z, ok := x[k]
			if !ok || !reflect.DeepEqual(n, z) {
				return difference(z, n, p+"."+k)
			}
		}
	case []any:
		x, ok := a.([]any)
		if !ok || len(v) != len(x) {
			return p + " length"
		}
		for i, n := range v {
			if !reflect.DeepEqual(n, x[i]) {
				return difference(x[i], n, p+"[]")
			}
		}
	}
	return p
}
