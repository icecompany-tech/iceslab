package corereleases

import (
	"bytes"
	"cmp"
	"encoding/json"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestCoreOperatorWrites(t *testing.T) {
	s := coreFixture(t)
	m, a := coreMux(s)
	g := huma.NewGroup(a)
	g.UseMiddleware(httpjson.ParseBody)
	RegisterWrites(g, s)
	req := func(method, p string, v obj) (int, obj) {
		t.Helper()
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		r := httptest.NewRequest(method, base+p, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		var out obj
		if e = json.Unmarshal(w.Body.Bytes(), &out); e != nil {
			t.Fatal("invalid JSON", w.Code)
		}
		return w.Code, out
	}
	check := func(method, p string, v obj, status int, code string) obj {
		t.Helper()
		n, o := req(method, p, v)
		if n != status || code != "" && o["error"] != code {
			t.Fatalf("%s %s: wanted %d %s, got %d %v", method, p, status, code, n, o["error"])
		}
		return o
	}
	c := obj{"name": "Row-fixture", "adapter": "xray", "source": "custom"}
	entry := check("POST", "?lang=en", c, 201, "")
	id := entry["id"].(string)
	c["name"] = "ＲＯＷ-fixture"
	check("POST", "", c, 409, "CATALOG_NAME_EXISTS")
	c["name"] = "xray"
	check("POST", "", c, 409, "CATALOG_NAME_EXISTS")
	link := obj{"version": "26.2.3", "arch": "amd64", "visibility": "always", "url": "https://github.com/example/testing/releases/download/v26.2.3/new.zip", "sha256": strings.Repeat("a", 64)}
	check("POST", "/"+id+"/custom", link, 200, "")
	link["sha256"] = strings.Repeat("b", 64)
	check("POST", "/"+id+"/custom", link, 409, "IMMUTABLE_ARTIFACT")
	check("POST", "/xray/custom", link, 409, "NOT_FILE_SOURCE")
	v := obj{"version": "26.2.3"}
	check("PUT", "/"+id+"/recommendation", v, 200, "")
	v["visibility"] = "hidden"
	check("PUT", "/"+id+"/visibility", v, 409, "DEFAULT_CANNOT_BE_HIDDEN")
	src := obj{"repository": "https://github.com/example/testing.git", "arches": []string{"amd64", "arm64"}, "enabled": true, "prereleases": false, "intervalHours": 6}
	out := check("PUT", "/mieru/source", src, 200, "")
	if out["settings"].(map[string]any)["repository"] != "example/testing" {
		t.Fatal("source URL not canonical")
	}
	src["arches"] = []string{"armv7"}
	check("PUT", "/mieru/source", src, 400, "INVALID_ARCH")
	src["arches"] = []string{"amd64"}
	check("PUT", "/"+id+"/source", src, 409, "NO_GITHUB_SOURCE")
	src["autoPublish"] = false
	check("PUT", "/hysteria/source", src, 200, "")
	h := obj{"label": "edit-hy", "version": "2.5.1", "publish": false, "files": []any{}}
	row := check("POST", "/hysteria/custom", h, 200, "")
	rid := row["id"].(string)
	check("POST", "/hysteria/"+rid+"/publish", obj{"revision": 1}, 400, "RELEASE_NOT_READY")
	h["id"] = rid
	h["revision"] = 1
	h["files"] = []any{obj{"arch": "amd64", "file": "hy", "url": "https://github.com/example/testing/releases/download/v1/hy", "sha256": strings.Repeat("c", 64)}}
	check("POST", "/hysteria/custom", h, 200, "")
	check("POST", "/hysteria/custom", h, 409, "DRAFT_CHANGED")
	h["revision"] = 2
	start := make(chan struct{})
	type outcome struct {
		status int
		code   string
	}
	done := make(chan outcome, 2)
	for range 2 {
		go func() {
			<-start
			n, v := req("POST", "/hysteria/"+rid+"/publish", obj{"revision": 2})
			code, _ := v["error"].(string)
			done <- outcome{n, code}
		}()
	}
	close(start)
	rr := []outcome{<-done, <-done}
	slices.SortFunc(rr, func(a, b outcome) int { return cmp.Compare(a.status, b.status) })
	if !slices.Equal(rr, []outcome{{200, ""}, {409, "DRAFT_CHANGED"}}) {
		t.Fatal("CAS outcomes", rr)
	}
	check("PUT", "/hysteria/recommendation", obj{"label": "edit-hy"}, 200, "")
	check("PUT", "/hysteria/recommendation", obj{"label": "missing"}, 409, "RELEASE_UNAVAILABLE")
	var ok bool
	if e := s.db.QueryRow(t.Context(), "SELECT r.published AND r.revision=3 AND r.label=s.recommended FROM catalog_releases r JOIN core_release_sources s USING(engine) WHERE r.id=$1", rid).Scan(&ok); e != nil || !ok {
		t.Fatal("catalog state", e)
	}
}
