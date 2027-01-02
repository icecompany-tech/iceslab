package cascades

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

type captureCascadeEdit struct {
	readService
	id    uuid.UUID
	patch input.Update
}

func (c *captureCascadeEdit) UpdateFields(_ context.Context, id uuid.UUID, patch input.Update) error {
	c.id, c.patch = id, patch
	return nil
}

func (c *captureCascadeEdit) Get(context.Context, uuid.UUID) (Cascade, error) {
	return Cascade{}, nil
}

func TestCascadeWriteContract(t *testing.T) {
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("cascade", "test")
	cfg.CreateHooks = nil
	api := humago.New(mux, cfg)
	group := huma.NewGroup(api)
	group.UseMiddleware(httpjson.ParseBody)
	capture := &captureCascadeEdit{}
	RegisterCreate(group, nil, nil)
	RegisterUpdate(group, capture, capture)
	paths := api.OpenAPI().Paths
	create := paths["/api/cascades"].Post.RequestBody
	update := paths["/api/cascades/{id}"].Put.RequestBody
	if !create.Required || !update.Required {
		t.Fatal("both operations need JSON")
	}
	post := create.Content["application/json"].Schema
	put := update.Content["application/json"].Schema
	if len(post.AnyOf) != 2 || len(post.Required) != 1 || post.Required[0] != "name" || len(put.Required) != 0 || len(put.AnyOf) != 0 {
		t.Fatal("create needs a name and a topology, edits can be partial")
	}
	if post.Properties["confirmEntryChange"] != nil || put.Properties["confirmEntryChange"] == nil {
		t.Fatal("confirmation belongs to updates")
	}
	for _, schema := range []*huma.Schema{post, put} {
		if *schema.Properties["positions"].MaxItems != input.MaxPositions || *schema.Properties["hops"].MaxItems != input.MaxHops || len(schema.DependentRequired) != 2 {
			t.Fatal("cascade limits or paired fields missing")
		}
		for _, array := range []string{"positions", "directions"} {
			params := schema.Properties[array].Items.Properties["linkParams"]
			mtu := params.Properties["greMtu"]
			if !slices.Equal(params.Properties["underlay"].Enum, []any{"direct", "awg", "gre"}) ||
				len(params.DependentRequired) != 0 || slices.Contains(params.Required, "greMtu") ||
				mtu == nil || mtu.Type != "integer" || mtu.Minimum == nil || *mtu.Minimum != input.MinGREMTU ||
				mtu.Maximum == nil || *mtu.Maximum != input.MaxGREMTU {
				t.Fatalf("%s is missing GRE or its MTU bounds", array)
			}
		}
	}
	id := uuid.New()
	const invalidGRE = `{"name":"gre","positions":[{"nodeIds":["11111111-1111-4111-8111-111111111111"],"position":0,"linkParams":{"greMtu":1400}}],"directions":[{"nodeIds":["22222222-2222-4222-8222-222222222222"]}]}`
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/cascades"},
		{http.MethodPut, "/api/cascades/" + id.String()},
	} {
		req := httptest.NewRequest(route.method, route.path, strings.NewReader(invalidGRE))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "greMtu") || capture.id != uuid.Nil {
			t.Fatalf("%s must reject greMtu without GRE before editing, got HTTP %d", route.method, res.Code)
		}
	}
	req := httptest.NewRequest("PUT", "/api/cascades/"+id.String(), strings.NewReader(`{"enabled":false,"confirmEntryChange":true}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != 200 || capture.id != id || !capture.patch.EnabledSet || capture.patch.Enabled || !capture.patch.ConfirmEntryChange || capture.patch.ModeSet {
		t.Fatalf("partial change lost (HTTP %d)", res.Code)
	}
}
