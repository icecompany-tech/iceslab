package cascades

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

type greMediaFixture struct {
	cascade Cascade
}

func (f greMediaFixture) List(context.Context) ([]Cascade, error)         { return []Cascade{f.cascade}, nil }
func (f greMediaFixture) Get(context.Context, uuid.UUID) (Cascade, error) { return f.cascade, nil }
func (f greMediaFixture) CreateAndRead(context.Context, input.Create) (Cascade, error) {
	return f.cascade, nil
}
func (greMediaFixture) UpdateFields(context.Context, uuid.UUID, input.Update) error { return nil }

func TestCascadeGREMediaType(t *testing.T) {
	id := uuid.New()
	f := greMediaFixture{cascade: Cascade{ID: id, Name: "demo",
		Positions:  []Position{{LinkParams: &LegParams{Underlay: new("gre"), GREMTU: new(1410)}}},
		Directions: []Direction{{LinkParams: &LegParams{Underlay: new("gre"), GREMTU: new(1420)}}},
	}}
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("cascade", "test")
	cfg.CreateHooks = nil
	api := humago.New(mux, cfg)
	group := huma.NewGroup(api)
	group.UseMiddleware(httpjson.ParseBody)
	Register(group, f)
	RegisterCreate(group, f, func(context.Context, string, *Cascade, error) {})
	RegisterUpdate(group, f, f)
	const create = `{"name":"demo","hops":[{"position":0,"nodeId":"11111111-1111-4111-8111-111111111111","entryProtocol":"xray","linkProtocol":"vless"},{"position":1,"nodeId":"22222222-2222-4222-8222-222222222222"}]}`
	for _, route := range []struct {
		name, method, path, body string
		status                   int
	}{
		{"list", http.MethodGet, "/api/cascades", "", http.StatusOK},
		{"get", http.MethodGet, "/api/cascades/" + id.String(), "", http.StatusOK},
		{"create", http.MethodPost, "/api/cascades", create, http.StatusCreated},
		{"update", http.MethodPut, "/api/cascades/" + id.String(), `{"name":"demo"}`, http.StatusOK},
	} {
		for _, variant := range []struct {
			accept, want string
		}{
			{"", cascadeJSON},
			{cascadeJSON, cascadeJSON},
			{"*/*", cascadeJSON},
			{cascadeGREJSON, cascadeGREJSON},
			{"application/vnd.iceslab.cascade-gre+json, application/json;q=0.8", cascadeGREJSON},
			{cascadeGREJSON + ", " + cascadeJSON, cascadeJSON},
			{cascadeGREJSON + ";q=0, " + cascadeJSON, cascadeJSON},
		} {
			t.Run(route.name+"/"+variant.accept, func(t *testing.T) {
				req := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
				req.Header.Set("Accept", variant.accept)
				if route.body != "" {
					req.Header.Set("Content-Type", cascadeJSON)
				}
				res := httptest.NewRecorder()
				mux.ServeHTTP(res, req)
				if res.Code != route.status || res.Header().Get("Content-Type") != variant.want ||
					res.Header().Get("Vary") != "Accept" {
					t.Fatalf("HTTP %d Content-Type=%q Vary=%q body=%s", res.Code, res.Header().Get("Content-Type"), res.Header().Get("Vary"), res.Body)
				}
				if !json.Valid(res.Body.Bytes()) {
					t.Fatal("invalid cascade JSON")
				}
				for _, field := range []string{`"greMtu":1410`, `"greMtu":1420`} {
					if strings.Contains(res.Body.String(), field) != (variant.want == cascadeGREJSON) {
						t.Fatalf("unexpected MTU projection: %s", res.Body)
					}
				}
			})
		}
	}
}
