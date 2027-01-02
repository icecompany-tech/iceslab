package nodes

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	topocontract "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type exposureNodesFake struct{ row fleet.NodeRow }

func (f exposureNodesFake) Page(context.Context, fleet.NodeFilter) ([]fleet.NodeRow, int, error) {
	return []fleet.NodeRow{f.row}, 1, nil
}
func (f exposureNodesFake) Live(context.Context, uuid.UUID) (fleet.NodeRow, bool, error) {
	return f.row, true, nil
}
func (f exposureNodesFake) ChainSecret(context.Context, uuid.UUID) ([]byte, bool, error) {
	return nil, false, nil
}
func (f exposureNodesFake) PolicyDrawn(context.Context, uuid.UUID) ([]byte, error) {
	return nil, nil
}

type exposureAgentFake struct{ ports fleet.UfwPorts }

func (f exposureAgentFake) ConnLog(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage(`{"sources":[],"checks":[]}`), nil
}
func (f exposureAgentFake) UfwPorts(context.Context, string) (fleet.UfwPorts, error) {
	return f.ports, nil
}

type exposurePushedFake struct{}

func (exposurePushedFake) Bindings(context.Context, uuid.UUID) ([]catalog.PushedBinding, error) {
	return nil, nil
}
func (exposurePushedFake) HostsByEngine(context.Context, []uuid.UUID) (map[uuid.UUID]map[string]int, error) {
	return nil, nil
}

type exposureTopologyFake struct{ owners map[string][]string }

func (exposureTopologyFake) PoliciesOf(context.Context, []uuid.UUID) (map[uuid.UUID]*uuid.UUID, error) {
	return nil, nil
}
func (exposureTopologyFake) CascadeNeeds(context.Context, []uuid.UUID) (map[uuid.UUID][]topocontract.EngineNeed, error) {
	return nil, nil
}
func (exposureTopologyFake) HiddenNodes(context.Context) (map[uuid.UUID]topocontract.HidingCascade, error) {
	return nil, nil
}
func (exposureTopologyFake) CascadeRulesOf(context.Context, uuid.UUID) ([]topocontract.CascadeRule, error) {
	return nil, nil
}
func (f exposureTopologyFake) ExposurePortCascades(_ context.Context, _ uuid.UUID, port int32, transport string) ([]string, error) {
	return f.owners[fmt.Sprintf("%d/%s", port, transport)], nil
}

func TestExposureAcceptsOnlyAssignedCascadePorts(t *testing.T) {
	id := uuid.New()
	view := New(Parts{
		Nodes:  exposureNodesFake{row: fleet.NodeRow{ID: id, Address: "node.example:1337"}},
		Agent:  exposureAgentFake{ports: fleet.UfwPorts{Managed: true, Ports: []fleet.UfwPort{{Port: 22, Proto: "tcp"}, {Port: 80, Proto: "tcp"}, {Port: 1337, Proto: "tcp"}, {Port: 24000, Proto: "tcp"}, {Port: 24000, Proto: "udp"}, {Port: 27000, Proto: "udp"}, {Port: 5555, Proto: "udp"}}}},
		Pushed: exposurePushedFake{},
		Topology: exposureTopologyFake{owners: map[string][]string{
			"24000/tcp": {"enabled-cascade"},
			"27000/udp": {"enabled-cascade"},
		}},
	})

	got, err := view.Exposure(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Extras == nil || len(*got.Extras) != 2 || (*got.Extras)[0] != "24000/udp" || (*got.Extras)[1] != "5555/udp" {
		t.Fatalf("extras = %#v", got.Extras)
	}
	if got.Expected == nil || len(*got.Expected) != 3 {
		t.Fatalf("expected boundary changed: %#v", got.Expected)
	}
}
