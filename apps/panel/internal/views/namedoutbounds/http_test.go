package namedoutbounds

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

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type outboundReads struct {
	rows []Outbound
	gets int
}

func (o *outboundReads) List(context.Context) ([]Outbound, error) { return o.rows, nil }

func (o *outboundReads) Get(_ context.Context, id uuid.UUID) (Outbound, error) {
	o.gets++
	for _, row := range o.rows {
		if row.ID == id {
			return row, nil
		}
	}
	return Outbound{}, kernel.Refuse(routing.CodeNamedOutboundNotFound, "no row")
}

func outboundAPI(reads *outboundReads) http.Handler {
	mux := http.NewServeMux()
	config := huma.DefaultConfig("named outbounds", "test")
	config.CreateHooks = nil
	Register(humago.New(mux, config), reads)
	return mux
}

func TestBothRoutesFilterOnlyTheUpstreamPasswordForRestrictedReaders(t *testing.T) {
	id := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	config := map[string]any{
		"password": "stored", "uuid": "example", "Password": "case-sensitive",
		"nested": map[string]any{"password": "nested"}, "number": json.Number("9007199254740993"),
	}
	api := outboundAPI(&outboundReads{rows: []Outbound{{ID: id, Config: config, UsedBy: []Use{}}}})
	for _, path := range []string{"/api/named-outbounds", "/api/named-outbounds/" + id.String()} {
		for _, restricted := range []bool{true, false} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if restricted {
				req = req.WithContext(kernel.WithRestrictedReply(req.Context()))
			}
			w := httptest.NewRecorder()
			api.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status %d", path, w.Code)
			}
			type row struct{ Config map[string]json.RawMessage }
			var body struct {
				row
				Outbounds []row
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			got := body.Config
			if path == "/api/named-outbounds" {
				if len(body.Outbounds) != 1 {
					t.Fatalf("got %d outbounds", len(body.Outbounds))
				}
				got = body.Outbounds[0].Config
			}
			want := map[string]string{"uuid": `"example"`, "Password": `"case-sensitive"`, "nested": `{"password":"nested"}`, "number": "9007199254740993"}
			if !restricted {
				want["password"] = `"stored"`
			}
			if len(got) != len(want) {
				t.Fatalf("%s restricted=%t: %d config fields, want %d", path, restricted, len(got), len(want))
			}
			for key, expected := range want {
				if string(got[key]) != expected {
					t.Errorf("%s restricted=%t: wrong value for %q", path, restricted, key)
				}
			}
		}
	}
}

func TestMissingOutboundPreservesTheRequestedID(t *testing.T) {
	const id = "12345678-ABCD-4000-8000-00000000000A"
	reads := &outboundReads{}
	api := outboundAPI(reads)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/named-outbounds/"+id, nil))
	want := `{"error":"NOT_FOUND","message":"Named outbound ` + id + ` not found"}`
	if w.Code != http.StatusNotFound || strings.TrimSpace(w.Body.String()) != want || reads.gets != 1 {
		t.Fatalf("unexpected missing-ID response: status %d, reads %d", w.Code, reads.gets)
	}
	w = httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/named-outbounds/invalid", nil))
	if w.Code != http.StatusBadRequest || reads.gets != 1 {
		t.Fatalf("invalid ID: status %d, reads %d", w.Code, reads.gets)
	}
}

func TestLegacyConfigShapesAndUsageOrder(t *testing.T) {
	uses := []topology.OutboundUse{{CascadeName: "A", DirectionTag: 1}, {CascadeName: "a", DirectionTag: 4}, {CascadeName: "a", DirectionTag: 2}}
	wantUses := []Use{{CascadeName: "a", DirectionTag: 2}, {CascadeName: "a", DirectionTag: 4}, {CascadeName: "A", DirectionTag: 1}}
	array := []any{"first", map[string]any{"password": "nested"}}
	for _, tc := range []struct{ stored, full, restricted any }{
		{nil, map[string]any{}, map[string]any{}},
		{array, array, map[string]any{"0": array[0], "1": array[1]}},
		{false, false, false},
		{"text", "text", "text"},
	} {
		got := toOutbound(routing.NamedOutbound{Config: tc.stored}, uses)
		if !reflect.DeepEqual(got.UsedBy, wantUses) || !reflect.DeepEqual(got.Config, tc.full) {
			t.Errorf("unexpected mapped outbound for %T", tc.stored)
		}
		if !reflect.DeepEqual(forRestrictedReader(got).Config, tc.restricted) {
			t.Errorf("unexpected restricted config for %T", tc.stored)
		}
	}
}
