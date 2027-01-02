package cascades

import (
	"encoding/json"
	"fmt"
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

func TestRegionalPoolConflictHTTP(t *testing.T) {
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("cascade", "test")
	cfg.CreateHooks = nil
	group := huma.NewGroup(humago.New(mux, cfg))
	group.UseMiddleware(httpjson.ParseBody)
	RegisterUpdate(group, dedicatedConflictWriter{err: fmt.Errorf("private fixture: %w", ErrRegionChanged)}, nil)
	req := httptest.NewRequest(http.MethodPut, "/api/cascades/"+uuid.NewString(), strings.NewReader(`{"enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	var body map[string]string
	if res.Code != http.StatusConflict || json.Unmarshal(res.Body.Bytes(), &body) != nil || len(body) != 2 || body["error"] != "REGIONAL_DIRECTION_CONFLICT" || strings.Contains(body["message"], "private fixture") {
		t.Fatal("unsafe regional refusal")
	}
}

func TestRegionalPoolProjection(t *testing.T) {
	entry, removed, one, two, dir := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	hops := []input.Hop{{NodeID: entry, Position: 0, EntryProtocol: strptr("xray"), LinkProtocol: strptr("vless")}, {NodeID: removed, Position: 1}}
	p := []input.Position{{NodeIDs: []uuid.UUID{entry}, EntryProtocol: strptr("xray"), LinkProtocol: strptr("vless")}}
	c := input.Create{Positions: p, Directions: []input.Direction{{ID: &dir, NodeIDs: []uuid.UUID{one, two}}}, Mode: "chain"}
	old := Parts{Directions: []StoredDirection{{ID: dir, Tag: 3, NodeIDs: []uuid.UUID{removed}}}, Hops: []Hop{{NodeID: entry, EntryProtocol: hops[0].EntryProtocol, LinkProtocol: hops[0].LinkProtocol}, {NodeID: removed, Position: 1}}}
	r, err := updateRequest(uuid.New(), cascadeUpdateRow{Mode: "chain", NextDirectionTag: 4}, old, input.Update{Create: c, PositionsSet: true, DirectionsSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hops) != 0 {
		t.Error("expanded pool kept previous single-exit route")
	}
	c.Hops = hops
	r, err = createTopology(uuid.New(), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hops) != 0 {
		t.Error("mixed create retained unrelated legacy hops")
	}
	c.Directions[0].NodeIDs = []uuid.UUID{one}
	r, err = updateRequest(uuid.New(), cascadeUpdateRow{Mode: "chain", NextDirectionTag: 4}, old, input.Update{Create: c, PositionsSet: true, DirectionsSet: true})
	if err != nil || len(r.Hops) != 2 || r.Hops[1].NodeID != one {
		t.Fatal("one survivor must restore matching projection")
	}
}
