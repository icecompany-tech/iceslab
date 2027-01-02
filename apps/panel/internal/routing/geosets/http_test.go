package geosets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

type testSetReader struct {
	set   routing.GeoSet
	found bool
	reads int
}

func (r *testSetReader) Get(context.Context, uuid.UUID) (routing.GeoSet, bool, error) {
	r.reads++
	return r.set, r.found, nil
}

func TestTagQueryAndRefusals(t *testing.T) {
	const path = "/api/geo-sets/FFFFFFFF-FFFF-4FFF-AFFF-FFFFFFFFFFFF/tags"
	r := &testSetReader{found: true, set: routing.GeoSet{Status: "broken", Current: &routing.GeoVersion{Version: "old", Tags: []map[string]any{{"name": "xa"}, {"name": "alpha"}}}}}
	mux := http.NewServeMux()
	config := huma.DefaultConfig("tags", "test")
	config.CreateHooks = nil
	Register(humago.New(mux, config), New(r))
	query := func(suffix string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path+suffix, nil))
		if w.Code != want {
			t.Fatalf("status %d, want %d", w.Code, want)
		}
		return w
	}
	for _, suffix := range []string{"?q=a&q=b", "?limit=1&limit=1", "?limit=", "?limit=2001", "?limit=1.5", "?q=" + url.QueryEscape(strings.Repeat("🙂", 65))} {
		query(suffix, 400)
	}
	if r.reads != 0 {
		t.Fatal("invalid query reached store")
	}
	w := query("?q=%20A%20&limit=1", 200)
	var got Tags
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 2 || got.Version != "old" || len(got.Tags) != 1 || got.Tags[0]["name"] != "alpha" {
		t.Fatalf("unexpected tag page: %+v", got)
	}
	r.set.Current = nil
	query("", 409)
	r.found = false
	if !strings.Contains(query("", 404).Body.String(), "FFFFFFFF-FFFF-4FFF-AFFF-FFFFFFFFFFFF") {
		t.Fatal("missing UUID lost original case")
	}
}
