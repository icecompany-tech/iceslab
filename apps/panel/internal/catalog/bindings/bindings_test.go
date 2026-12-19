package bindings_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

type fake struct {
	rows  []bindings.Row
	ports []int32
}

func (f fake) Bindings(context.Context, *uuid.UUID, *uuid.UUID) ([]bindings.Row, error) {
	return f.rows, nil
}

func (f fake) BindingByID(context.Context, uuid.UUID) (bindings.Row, error) { return f.rows[0], nil }

func (f fake) PortsOnNode(context.Context, uuid.UUID) ([]int32, error) { return f.ports, nil }

type facts map[uuid.UUID]fleet.Facts

func (f facts) Facts(context.Context, []uuid.UUID) (map[uuid.UUID]fleet.Facts, error) { return f, nil }

func TestDeletedNodesLeaveTheListAndUnknownIsNotFalse(t *testing.T) {
	live, gone, silent := uuid.New(), uuid.New(), uuid.New()
	s := bindings.New(fake{rows: []bindings.Row{
		{ID: uuid.New(), NodeID: live, Protocol: "tuic", Transport: "udp"},
		{ID: uuid.New(), NodeID: gone, Protocol: "xray"},
		{ID: uuid.New(), NodeID: silent, Protocol: "xray", Transport: "x"},
	}}, facts{live: {Engines: []string{"xray"}}, gone: {Deleted: true}, silent: {}})
	got, err := s.List(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("a deleted node's binding is left out: %d", len(got))
	}
	if r := got[0].RendersProfile; r == nil || *r {
		t.Errorf("tuic runs on sing-box, the node reported xray only: %v", r)
	}
	if got[1].RendersProfile != nil {
		t.Error("a node that never said its engines answers nothing, not false")
	}
	if got[0].Transport != "udp" || got[1].Transport != "tcp" {
		t.Error("anything but udp is tcp")
	}
}

func TestTheNextFreePort(t *testing.T) {
	cases := []struct {
		used []int32
		want int32
	}{
		{nil, 443},
		{[]int32{443, 8443}, 2053},
		{[]int32{443, 8443, 2053, 2083, 2087, 2096, 20000}, 20001},
	}
	for _, c := range cases {
		got, err := bindings.New(fake{ports: c.used}, facts{}).NextFreePort(context.Background(), uuid.New())
		if err != nil || got != c.want {
			t.Errorf("used %v: got %d, want %d", c.used, got, c.want)
		}
	}
}
