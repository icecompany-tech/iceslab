package cascades

import (
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

func TestUpdateRequestPreservesDirectionIdentityAndTag(t *testing.T) {
	first, second := uuid.New(), uuid.New()
	old := Parts{Directions: []StoredDirection{{ID: first, Tag: 4}, {ID: second, Tag: 9}}}
	req, err := updateRequest(uuid.New(), cascadeUpdateRow{Mode: "chain", NextDirectionTag: 10}, old, input.Update{
		PositionsSet: true, DirectionsSet: true,
		Positions:  []input.Position{{Position: 0, NodeIDs: []uuid.UUID{uuid.New()}, EntryProtocol: strptr("xray"), LinkProtocol: strptr("vless")}},
		Directions: []input.Direction{{ID: &second, NodeIDs: []uuid.UUID{uuid.New()}}, {NodeIDs: []uuid.UUID{uuid.New()}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(req.DirectionPlans) != 2 || req.DirectionPlans[0].ID != second || req.DirectionPlans[0].Tag != 9 {
		t.Fatalf("existing direction identity/tag not preserved: %+v", req.DirectionPlans)
	}
	if req.DirectionPlans[1].ID == first || req.DirectionPlans[1].Tag <= 9 {
		t.Fatalf("new direction reused an old identity/tag: %+v", req.DirectionPlans)
	}
}

func strptr(value string) *string { return &value }
