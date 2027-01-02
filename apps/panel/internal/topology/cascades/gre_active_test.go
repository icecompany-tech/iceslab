package cascades

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestActiveGREEndpointRequiresBothCurrentReceipts(t *testing.T) {
	now := time.Now().UTC()
	expires := now.Add(time.Second)
	later := expires.Add(time.Second)
	a := GREAllocation{CascadeID: uuid.New(), LinkID: uuid.New(), From: uuid.New(), To: uuid.New(),
		FromOuter: "198.51.100.2", ToOuter: "198.51.100.3", Slot: 1, MTU: 1400, Revision: 4}
	s := greAttemptState{ID: uuid.New(), Allocation: a, Revision: a.Revision,
		Generations: GREGenerations{From: uuid.New(), To: uuid.New()},
		Phase:       wire.GREActivated, Deadline: now.Add(20 * time.Second), IntentUntil: now.Add(30 * time.Second)}
	s.Acks[0] = &wire.GREACK{GREIdentity: s.identity(0), Phase: wire.GREActivated, ExpiresAt: &later}
	s.Acks[1] = &wire.GREACK{GREIdentity: s.identity(1), Phase: wire.GREActivated, ExpiresAt: &expires}
	left, until, err := activeGREEndpoint(a, s, a.From, s.Generations, now)
	if err != nil || !until.Equal(expires) {
		t.Fatalf("expected minimum expiry: got %v, err %v", until, err)
	}
	right, _, err := activeGREEndpoint(a, s, a.To, s.Generations, now)
	if err != nil || right.LocalOuter != left.RemoteOuter || right.RemoteInner+"/32" != left.LocalInnerCIDR {
		t.Fatalf("receiver material was not mirrored: %v", err)
	}
	if _, _, err := activeGREEndpoint(a, s, a.From, s.Generations, expires); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("expired proof returned material: %v", err)
	}
	invalid := s
	invalid.Acks[1] = nil
	if _, _, err := activeGREEndpoint(a, invalid, a.From, s.Generations, now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("single ACK returned material: %v", err)
	}
	newGeneration := s.Generations
	newGeneration.To = uuid.New()
	if _, _, err := activeGREEndpoint(a, s, a.From, newGeneration, now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("stale generation proof returned material: %v", err)
	}
	a.Revision++
	if _, _, err := activeGREEndpoint(a, s, a.From, s.Generations, now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("different revision returned material: %v", err)
	}
}

func TestPlannedGRELegRequiresCurrentTopology(t *testing.T) {
	from, to := uuid.New(), uuid.New()
	key := legKey{pair: nodePair{from, to}, tag: 2}
	parts := Parts{
		Positions: []StoredPosition{{NodeIDs: []uuid.UUID{from}, Position: 0, EntryProtocol: new("xray"), LinkProtocol: new("vless")}},
		Directions: []StoredDirection{{ID: uuid.New(), Tag: 2, NodeIDs: []uuid.UUID{to},
			LinkParams: []byte(`{"underlay":"gre","greMtu":1420}`)}},
		Links: []StoredLink{{FromNodeID: from, ToNodeID: to, DirectionTag: 2}},
	}
	if leg, err := plannedGRELeg(parts, key); err != nil || leg.greMTU != 1420 || leg.cell != "vless" {
		t.Fatalf("current GRE leg: mtu=%d, cell=%s, err=%v", leg.greMTU, leg.cell, err)
	}
	parts.Directions[0].LinkParams = []byte(`{"underlay":"direct"}`)
	if _, err := plannedGRELeg(parts, key); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("changed transport retained old GRE material: %v", err)
	}
	parts.Directions[0].LinkParams = []byte(`{"underlay":"gre"}`)
	parts.Links = nil
	if _, err := plannedGRELeg(parts, key); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("missing link retained old GRE material: %v", err)
	}
}
