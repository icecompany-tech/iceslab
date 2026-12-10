package templates

import (
	"encoding/json"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTemplateReadHTTP(t *testing.T) {
	s, _ := fixture(t)
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("fixture", "test"))
	h := huma.NewGroup(api)
	h.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		ctx.SetHeader("Cache-Control", "no-store")
		if ctx.Header("Fixture-Session") == "yes" {
			ctx = huma.WithContext(ctx, kernel.WithPrincipal(ctx.Context(), kernel.Principal{AdminID: "synthetic"}))
		}
		next(ctx)
	})
	RegisterReads(api, h, s)
	get := func(path string, session bool, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		if session {
			r.Header.Set("Fixture-Session", "yes")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d expected %d: %s", w.Code, want, w.Body.String())
		}
		if path != base && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("history not private")
		}
		var obj map[string]any
		if e := json.Unmarshal(w.Body.Bytes(), &obj); e != nil {
			t.Fatal(e)
		}
		return obj
	}
	if r := get(base, true, 200); len(r["templates"].([]any)) != 6 {
		t.Fatal("catalog count")
	}
	id := defaults()[0].ID
	root := base + "/" + id + "/revisions"
	if r := get(root, false, 403); r["error"] != "TEMPLATE_HISTORY_ADMIN_ONLY" {
		t.Fatal(r)
	}
	if r := get(root+"?before=0x1", true, 200); len(r["revisions"].([]any)) != 0 || r["nextBefore"] != nil {
		t.Fatal("empty page shape")
	}
	for _, x := range []string{"?before=", "?before=1&before=2", "?before=1.5", "?before=2147483648"} {
		r := get(root+x, true, 400)
		if len(r["issues"].([]any)) != 1 {
			t.Fatal(r)
		}
	}
	if r := get(base+"/bad/revisions/0/diff", true, 400); len(r["issues"].([]any)) != 2 {
		t.Fatal("invalid path issue order/number")
	}
	if r := get(root+"/22/diff", true, 404); r["error"] != "TEMPLATE_REVISION_NOT_FOUND" || r["currentRevision"] != float64(1) {
		t.Fatal(r)
	}
	if r := get(base+"/"+uuid.NewString()+"/revisions", true, 404); len(r) != 1 || r["error"] != "TEMPLATE_REVISION_NOT_FOUND" {
		t.Fatal(r)
	}
	if r := get(root+"/1/diff", true, 200); r["before"].(map[string]any)["isBuiltIn"] != true || len(r["after"].(map[string]any)) != 3 {
		t.Fatal("wrong diff shape")
	}
}
