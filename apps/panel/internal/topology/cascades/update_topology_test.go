package cascades

import (
	"fmt"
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

func TestUpdateRequestPreservesStoredGREMTU(t *testing.T) {
	from, to, directionID := uuid.New(), uuid.New(), uuid.New()
	old := Parts{
		Positions:  []StoredPosition{{Position: 0, LinkParams: []byte(`{"underlay":"gre","greMtu":1410}`)}},
		Directions: []StoredDirection{{ID: directionID, Tag: 1, LinkParams: []byte(`{"underlay":"gre","greMtu":1420}`)}},
	}
	for _, tc := range []struct {
		name, options string
		want          [2]int
	}{
		{"omitted", "", [2]int{1410, 1420}},
		{"legacy read", `,"linkParams":{"underlay":"gre"}`, [2]int{1410, 1420}},
		{"explicit mtu", `,"linkParams":{"underlay":"gre","greMtu":1450}`, [2]int{1450, 1450}},
		{"switch transport", `,"linkParams":{"underlay":"direct"}`, [2]int{}},
		{"explicit null", `,"linkParams":null`, [2]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Appendf(nil, `{"positions":[{"position":0,"nodeIds":[%q],"entryProtocol":"xray","linkProtocol":"vless"%s}],"directions":[{"id":%q,"nodeIds":[%q]%s}]}`,
				from.String(), tc.options, directionID.String(), to.String(), tc.options)
			in, err := input.ParseUpdate(raw)
			if err != nil {
				t.Fatal(err)
			}
			req, err := updateRequest(uuid.New(), cascadeUpdateRow{Mode: "chain", NextDirectionTag: 2}, old, in)
			if err != nil {
				t.Fatal(err)
			}
			var mtus [2]int
			for i, p := range []*input.LinkParams{req.Positions[0].LinkParams, req.DirectionPlans[0].Input.LinkParams} {
				if p != nil && p.GREMTU != nil {
					mtus[i] = *p.GREMTU
				}
			}
			if mtus != tc.want {
				t.Fatalf("GRE MTUs = %v, want %v", mtus, tc.want)
			}
		})
	}
}

func strptr(value string) *string { return &value }
