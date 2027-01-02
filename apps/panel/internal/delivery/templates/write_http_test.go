package templates

import (
	"bytes"
	"encoding/json"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTemplateWriteHTTP(t *testing.T) {
	s, _ := fixture(t)
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("test", "1")
	cfg.CreateHooks = nil
	api := humago.New(mux, cfg)
	h := huma.NewGroup(api)
	h.UseMiddleware(func(c huma.Context, next func(huma.Context)) {
		c.SetHeader("Cache-Control", "no-store")
		if c.Header("Fixture-Session") == "yes" {
			c = huma.WithContext(c, kernel.WithPrincipal(c.Context(), kernel.Principal{AdminID: "synthetic", AdminLabel: "operator"}))
		}
		next(c)
	})
	h.UseMiddleware(httpjson.ParseBody)
	g := huma.NewGroup(api)
	g.UseMiddleware(httpjson.ParseBody)
	RegisterWrites(g, h, s)
	call := func(method, path string, data any, want int, session bool) map[string]any {
		t.Helper()
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, base+path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		if session {
			r.Header.Set("Fixture-Session", "yes")
		}
		rw := httptest.NewRecorder()
		mux.ServeHTTP(rw, r)
		if rw.Code != want {
			t.Fatalf("%s %s: %d / %d: %s", method, path, rw.Code, want, rw.Body.String())
		}
		var obj map[string]any
		if rw.Body.Len() > 0 {
			if e := json.Unmarshal(rw.Body.Bytes(), &obj); e != nil {
				t.Fatal(e)
			}
		}
		return obj
	}
	made := call("POST", "", map[string]any{"name": "  Custom  ", "type": "singbox", "body": "{}"}, 201, false)
	if len(made) != 7 || made["name"] != "Custom" || made["currentRevision"] != float64(1) {
		t.Fatal(made)
	}
	id := "/" + made["id"].(string)
	if got := call("PUT", id, map[string]any{"body": "{\"outbounds\":[]}", "expectedCurrentRevision": 1}, 200, false); got["currentRevision"] != float64(2) {
		t.Fatal(got)
	}
	if got := call("PUT", id, map[string]any{"expectedCurrentRevision": 1}, 409, false); len(got) != 2 || got["currentRevision"] != float64(2) {
		t.Fatal(got)
	}
	missing := httptest.NewRequest(http.MethodPost, base+id+"/revisions/1/restore", nil)
	missing.Header.Set("Fixture-Session", "yes")
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, missing)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("restore without body: %d", recorder.Code)
	}
	if got := call("POST", id+"/revisions/1/restore", map[string]any{"expectedCurrentRevision": 2}, 403, false); got["error"] != "TEMPLATE_HISTORY_ADMIN_ONLY" {
		t.Fatal(got)
	}
	if got := call("POST", id+"/revisions/1/restore", map[string]any{"expectedCurrentRevision": 2}, 200, true); len(got) != 2 || len(got["template"].(map[string]any)) != 6 || got["currentRevision"] != float64(3) {
		t.Fatal(got)
	}
	if got := call("POST", id+"/restore-default", nil, 409, false); got["error"] != "TEMPLATE_NOT_DEFAULT" {
		t.Fatal(got)
	}
	if got := call("POST", "/import", map[string]any{"body": "proxies: []\n"}, 200, false); got["template"].(map[string]any)["type"] != nil {
		t.Fatal(got)
	}
	if got := call("POST", "", map[string]any{}, 400, false); len(got["issues"].([]any)) != 3 {
		t.Fatal(got)
	}
	call("DELETE", id, nil, 204, false)
	call("DELETE", id, nil, 404, false)
}
