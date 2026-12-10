package hosts_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/hosts"
)

type emptyRows struct {
	filters []catalog.HostFilter
}

func (s *emptyRows) List(_ context.Context, filter catalog.HostFilter) ([]catalog.Host, error) {
	s.filters = append(s.filters, filter)
	return nil, nil
}

func hostAPI(rows *emptyRows) http.Handler {
	mux := http.NewServeMux()
	conf := huma.DefaultConfig("hosts test", "test")
	conf.CreateHooks = nil
	f := newFake()
	hosts.Register(humago.New(mux, conf), hosts.New(rows, f, f, f, f))
	return mux
}

func TestListFiltersCollectIssuesBeforeReading(t *testing.T) {
	rows := &emptyRows{}
	api := hostAPI(rows)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest("GET", "/api/hosts?nodeId=%25&profileId=bad&profileId=bad&bindingId=", nil))
	var body struct {
		Error  string
		Issues []struct {
			Code string
			Path []string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 400 || body.Error != "VALIDATION_ERROR" || len(body.Issues) != 3 || len(rows.filters) != 0 {
		t.Fatalf("status %d, body %s, reads %d", w.Code, w.Body, len(rows.filters))
	}
	for i, want := range []struct{ key, code string }{{"bindingId", "invalid_format"}, {"profileId", "invalid_type"}, {"nodeId", "invalid_format"}} {
		issue := body.Issues[i]
		if issue.Code != want.code || !reflect.DeepEqual(issue.Path, []string{want.key}) {
			t.Fatalf("issue %d: %+v", i, issue)
		}
	}
}

func TestListAppliesAllSuppliedUUIDFilters(t *testing.T) {
	b, p, n := uuid.New(), uuid.New(), uuid.New()
	rows := &emptyRows{}
	api := hostAPI(rows)
	for _, tc := range []struct {
		query string
		want  catalog.HostFilter
	}{
		{"?unknown=ignored", catalog.HostFilter{}},
		{"?bindingId=" + b.String() + "&profileId=" + p.String() + "&nodeId=" + n.String(), catalog.HostFilter{BindingID: &b, ProfileID: &p, NodeID: &n}},
	} {
		rows.filters = nil
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest("GET", "/api/hosts"+tc.query, nil))
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"hosts":[]}` || !reflect.DeepEqual(rows.filters, []catalog.HostFilter{tc.want}) {
			t.Fatalf("status %d, body %s, filter %+v", w.Code, w.Body, rows.filters)
		}
	}
}

func TestMissingHostAndMissingFreshnessHaveDistinctResponses(t *testing.T) {
	const id = "12345678-ABCD-4000-8000-00000000000A"
	api := hostAPI(&emptyRows{})
	for tail, want := range map[string]map[string]string{
		"":           {"error": "NOT_FOUND", "message": "Host " + id + " not found"},
		"/freshness": {"error": "NOT_FOUND"},
	} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest("GET", "/api/hosts/"+id+tail, nil))
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != 404 || !reflect.DeepEqual(body, want) {
			t.Errorf("tail %q: status %d, body %s", tail, w.Code, w.Body)
		}
	}
}
