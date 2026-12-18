package render

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

func TestStoredGREFinalPositionUsesDirectionOverride(t *testing.T) {
	topo := &topology.ChainTopology{
		Positions: []topology.ChainPosition{{LinkParams: []byte("{\"underlay\":\"gre\"}")}},
		Directions: []topology.ChainDirection{{
			LinkParams: []byte("{\"underlay\":\"direct\"}"), NodeIDs: []uuid.UUID{uuid.New()},
		}},
	}
	if hasGREUnderlay(topo) {
		t.Fatal("explicit Direct direction must override the final position")
	}
}

type greStoredTopology struct {
	chainTopology
	topology.ChainTopology
}

func (g greStoredTopology) ChainTopologyOf(context.Context, uuid.UUID) (*topology.ChainTopology, error) {
	return &g.ChainTopology, nil
}

func TestStoredGREBlocksLegacyAndChainRendering(t *testing.T) {
	for _, tcase := range []topology.ChainTopology{
		{Positions: []topology.ChainPosition{{LinkParams: []byte("{\"underlay\":\"gre\"}")}, {}}},
		{Positions: []topology.ChainPosition{{LinkParams: []byte("{\"underlay\":\"gre\"}")}},
			Directions: []topology.ChainDirection{{NodeIDs: []uuid.UUID{uuid.New()}}}},
		{Directions: []topology.ChainDirection{{LinkParams: []byte("{\"underlay\":\"gre\"}")}}},
	} {
		r := New(nil, nil).WithChain(ChainSources{Topology: greStoredTopology{ChainTopology: tcase}})
		node := uuid.New()
		got, err := r.legacyFragments(t.Context(), node)
		if got != nil || err == nil || !strings.Contains(err.Error(), "GRE") {
			t.Fatal("legacy render did not refuse GRE")
		}
		chain, err := r.chainFor(t.Context(), node, fleet.RenderFacts{}, nil)
		if chain != nil || err == nil || !strings.Contains(err.Error(), "GRE") {
			t.Fatal("chain render did not refuse GRE")
		}
	}
}
