package cascades

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

func TestUpdatedTopologyMembersIncludesOldAndNewPoolsSortedUnique(t *testing.T) {
	common := uuid.UUID{15: 1}
	oldHopOnly := uuid.UUID{15: 2}
	oldPositionOnly := uuid.UUID{15: 3}
	oldDirectionOnly := uuid.UUID{15: 4}
	oldTunnelOnly := uuid.UUID{15: 5}
	oldLinkOnly := uuid.UUID{15: 6}
	newPositionOnly := uuid.UUID{15: 7}
	old := Parts{
		Hops:       []Hop{{NodeID: common}, {NodeID: oldHopOnly}},
		Positions:  []StoredPosition{{NodeIDs: []uuid.UUID{common, oldPositionOnly}}},
		Directions: []StoredDirection{{NodeIDs: []uuid.UUID{common, oldDirectionOnly}}},
		Tunnels:    []StoredTunnel{{FromNodeID: oldTunnelOnly, ToNodeID: common}},
		Links:      []StoredLink{{FromNodeID: oldLinkOnly, ToNodeID: common}},
	}
	req := TopologyMaterialRequest{
		Hops:       []input.Hop{{NodeID: common}},
		Positions:  []input.Position{{NodeIDs: []uuid.UUID{common, newPositionOnly}}},
		Directions: []input.Direction{{NodeIDs: []uuid.UUID{common}}},
	}
	got := updatedTopologyMembers(old, req)
	want := []uuid.UUID{{15: 1}, {15: 2}, {15: 3}, {15: 4}, {15: 5}, {15: 6}, {15: 7}}
	if !slices.Equal(got, want) {
		t.Fatalf("members=%v want=%v", got, want)
	}
}
