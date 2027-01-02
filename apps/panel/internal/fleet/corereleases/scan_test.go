package corereleases

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCoreMetadataWorkflow(t *testing.T) {
	s := coreFixture(t)
	ctx := t.Context()
	m, api := coreMux(s)
	g := huma.NewGroup(api)
	g.UseMiddleware(httpjson.ParseBody)
	RegisterWrites(g, s)
	var marker atomic.Int32
	var calls atomic.Int32
	var start, release chan struct{}
	s.fetch = func(c context.Context, raw string, limit int, code string) ([]byte, error) {
		calls.Add(1)
		u, e := url.Parse(raw)
		if e != nil || !metadataURL(u) || limit != 12<<20 && limit != 4<<20 {
			t.Errorf("unexpected metadata request")
			return nil, deny(502, "SOURCE_UNAVAILABLE")
		}
		if start != nil {
			select {
			case start <- struct{}{}:
			case <-c.Done():
				return nil, c.Err()
			}
			select {
			case <-release:
			case <-c.Done():
				return nil, c.Err()
			}
		}
		remote := strings.Contains(raw, "/XTLS/Xray-core/")
		tag, asset := "v2.12.5", static.Manifest["hysteria"].Releases[0].Assets["amd64"].File
		if remote {
			tag, asset = "v26.4.1", names("xray", "26.4.1", "amd64")[0]
		}
		ch := "a"
		if marker.Load() != 0 {
			ch = "b"
		}
		r := obj{"id": 71, "tag_name": tag, "draft": false, "prerelease": false, "assets": []any{obj{"name": asset, "digest": "sha256:" + strings.Repeat(ch, 64)}}}
		if strings.Contains(u.Path, "/tags/") || strings.HasSuffix(u.Path, "/latest") {
			return json.Marshal(r)
		}
		return json.Marshal([]obj{r})
	}
	req := func(method, path string, v any) (int, obj) {
		t.Helper()
		b, _ := json.Marshal(v)
		r := httptest.NewRequest(method, base+path, bytes.NewReader(b))
		if method != "GET" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		var out obj
		if json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("non-json metadata response", w.Code)
		}
		return w.Code, out
	}
	want := func(method, path string, v any, n int, code string) obj {
		t.Helper()
		got, b := req(method, path, v)
		if got != n || code != "" && b["error"] != code {
			t.Fatalf("%s %s=%d/%v", method, path, got, b["error"])
		}
		return b
	}
	if u := want("GET", "/xray/upstream", nil, 200, ""); len(u["releases"].([]any)) != 1 {
		t.Fatal("no upstream metadata")
	}
	before := calls.Load()
	want("POST", "/xray/download", obj{"releaseUrl": "https://github.com/other/repository/releases/tag/v26.4.1"}, 400, "RELEASE_REPOSITORY_MISMATCH")
	if calls.Load() != before {
		t.Fatal("unconfigured repository contacted")
	}
	want("PUT", "/xray/source", obj{"repository": "XTLS/Xray-core", "enabled": true, "prereleases": false, "intervalHours": 6, "arches": []string{"amd64"}}, 200, "")
	start, release = make(chan struct{}), make(chan struct{})
	done := make(chan int, 1)
	go func() { status, _ := req("POST", "/xray/scan", obj{}); done <- status }()
	select {
	case <-start:
	case <-time.After(12 * time.Second):
		close(release)
		t.Fatal("scan did not reach source")
	}
	want("POST", "/xray/scan", obj{}, 409, "SCAN_RUNNING")
	want("PUT", "/xray/source", obj{"repository": "a/b", "enabled": true, "prereleases": false, "intervalHours": 6, "arches": []string{"amd64"}}, 409, "SCAN_RUNNING")
	close(release)
	if n := <-done; n != 200 {
		t.Fatalf("scan %d", n)
	}
	start = nil
	sel := want("GET", "/xray/choices?arch=amd64", nil, 200, "")
	found := false
	for _, r := range sel["releases"].([]any) {
		if r.(map[string]any)["label"] == "26.4.1" {
			found = true
		}
	}
	if !found {
		t.Fatal("newest scanned release not eligible")
	}
	dl := want("POST", "/xray/download", obj{"releaseUrl": "https://github.com/XTLS/Xray-core/releases/tag/v26.4.1", "arches": []string{"amd64"}}, 200, "")
	if dl["importResult"].(map[string]any)["version"] != "26.4.1" {
		t.Fatal("download version")
	}
	marker.Store(1)
	want("POST", "/xray/retry", obj{"version": "26.4.1", "arch": "amd64"}, 200, "")
	var safe bool
	if e := s.db.QueryRow(ctx, `SELECT assets->0->>'sha256'=$1 AND assets->0->>'issue'='UPSTREAM_CHANGED' AND NOT (assets->0->>'verified')::boolean FROM xray_catalog_versions WHERE catalog_id='xray' AND version='26.4.1'`, strings.Repeat("a", 64)).Scan(&safe); e != nil || !safe {
		t.Fatal("recorded digest changed", e)
	}
	want("PUT", "/hysteria/source", obj{"repository": "example/hysteria", "enabled": true, "autoPublish": true, "prereleases": false, "intervalHours": 6}, 200, "")
	marker.Store(0)
	want("POST", "/hysteria/scan", obj{}, 200, "")
	marker.Store(1)
	want("POST", "/hysteria/scan", obj{}, 200, "")
	if e := s.db.QueryRow(ctx, `SELECT published AND issue='UPSTREAM_CHANGED' AND manifest->0->>'sha256'=$1 FROM catalog_releases WHERE source_key='example/hysteria/71'`, strings.Repeat("a", 64)).Scan(&safe); e != nil || !safe {
		t.Fatal("published Hysteria identity changed", e)
	}
	before = calls.Load()
	if e := s.ScanDue(ctx); e != nil || calls.Load() != before {
		t.Fatal("due scan ignored interval", e)
	}
}
