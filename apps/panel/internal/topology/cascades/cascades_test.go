package cascades_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
)

type fake struct{ parts cascades.Parts }

func (f fake) Cascades(context.Context) ([]cascades.Row, error) { return nil, nil }

func (f fake) CascadeByID(_ context.Context, id uuid.UUID) (cascades.Row, error) {
	return cascades.Row{ID: id, Name: "c", NextDirectionTag: 3}, nil
}

func (f fake) Parts(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]cascades.Parts, error) {
	return map[uuid.UUID]cascades.Parts{ids[0]: f.parts}, nil
}

type names struct{}

func (names) Names(context.Context, []uuid.UUID) (map[uuid.UUID]string, error) { return nil, nil }

type policies struct{}

func (policies) List(context.Context) ([]contract.RoutePolicy, error) { return nil, nil }

func get(t *testing.T, p cascades.Parts) cascades.Cascade {
	t.Helper()
	c, err := cascades.New(fake{parts: p}, names{}, policies{}).Get(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLegParamsKeepOnlyWhatThisBuildKnows(t *testing.T) {
	c := get(t, cascades.Parts{Positions: []cascades.StoredPosition{
		{Position: 0, LinkParams: []byte(`{"congestion":"cubic","underlay":"wireguard","x":1}`)},
		{Position: 1, LinkParams: []byte(`{"congestion":"brutal"}`)},
		{Position: 2, LinkParams: []byte(`[1,2]`)},
	}})
	if p := c.Positions[0].LinkParams; p == nil || p.Congestion == nil || *p.Congestion != "cubic" || p.Underlay != nil {
		t.Errorf("known congestion kept, unknown underlay dropped: %+v", p)
	}
	if c.Positions[1].LinkParams != nil || c.Positions[2].LinkParams != nil {
		t.Error("nothing known is null, not an empty object")
	}
	if c.Positions[0].NodeIDs == nil || c.Hops == nil || c.Tunnels == nil {
		t.Error("empty lists are lists")
	}
}

func TestTheLinkPortClosesOnlyWhenEveryLegIntoItRidesATunnel(t *testing.T) {
	entry, exitA, exitB := uuid.New(), uuid.New(), uuid.New()
	awg := []byte(`{"underlay":"awg"}`)
	base := cascades.Parts{
		Positions:  []cascades.StoredPosition{{Position: 0, NodeIDs: []uuid.UUID{entry}}},
		Directions: []cascades.StoredDirection{{Tag: 1, NodeIDs: []uuid.UUID{exitA, exitB}, LinkParams: awg}},
		Tunnels:    []cascades.StoredTunnel{{FromNodeID: entry, ToNodeID: exitA, Index: 65, Port: 27065}},
		Links:      []cascades.StoredLink{{FromNodeID: entry, ToNodeID: exitA, DirectionTag: 1}},
	}
	c := get(t, base)
	tun := c.Tunnels[0]
	if tun.Iface != "awg-l65" || tun.Network != "10.67.1.4/30" || tun.FromAddress != "10.67.1.5" || tun.ToAddress != "10.67.1.6" {
		t.Errorf("addresses of index 65: %+v", tun)
	}
	if tun.PublicLinkPortOpen {
		t.Error("the only leg into exitA rides the tunnel: the port is closed")
	}
	base.Links = append(base.Links, cascades.StoredLink{FromNodeID: uuid.New(), ToNodeID: exitA, DirectionTag: 1})
	if !get(t, base).Tunnels[0].PublicLinkPortOpen {
		t.Error("a second leg into exitA without a tunnel keeps the wildcard listener")
	}
}
