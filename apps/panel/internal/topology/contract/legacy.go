package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/sqlcgen"
)

// Hop is one hop of a cascade from before the topology tables, its leg to the next
// hop as stored.
type Hop struct {
	NodeID        uuid.UUID
	Position      int32
	EntryProtocol *string
	LinkConfig    []byte
}

// HopCascade is a cascade drawn from its hops: chain or balancer, hops by position.
type HopCascade struct {
	ID   uuid.UUID
	Mode string
	Hops []Hop
}

func (r *Reader) dead(ctx context.Context) ([]uuid.UUID, error) {
	members, err := r.store.enabledMembers(ctx)
	if err != nil {
		return nil, err
	}
	dead := []uuid.UUID{}
	for id := range deadOf(members) {
		dead = append(dead, id)
	}
	return dead, nil
}

// HopCascadeOf gives the oldest enabled cascade, not dead, that holds the node as a
// hop (cascade.service.ts:3158-3175); nil when there is none.
func (r *Reader) HopCascadeOf(ctx context.Context, node uuid.UUID) (*HopCascade, error) {
	dead, err := r.dead(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.store.queries.HopCascadeOf(ctx, sqlcgen.HopCascadeOfParams{Dead: dead, NodeID: node})
	if err != nil {
		return nil, fmt.Errorf("hop cascade: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	hops, err := r.store.queries.HopsOf(ctx, rows[0].ID)
	if err != nil {
		return nil, fmt.Errorf("hops: %w", err)
	}
	out := &HopCascade{ID: rows[0].ID, Mode: rows[0].Mode}
	for _, h := range hops {
		out.Hops = append(out.Hops, Hop{NodeID: h.NodeID, Position: h.Position, EntryProtocol: h.EntryProtocol, LinkConfig: h.LinkConfig})
	}
	return out, nil
}

// LegsFrom counts the legs a node dials into one direction of a cascade.
func (r *Reader) LegsFrom(ctx context.Context, cascade, node uuid.UUID, tag int32) (int, error) {
	n, err := r.store.queries.LegsFrom(ctx, sqlcgen.LegsFromParams{CascadeID: cascade, NodeID: node, DirectionTag: tag})
	if err != nil {
		return 0, fmt.Errorf("legs from node: %w", err)
	}
	return int(n), nil
}

// GateDirection is a way out as the subscription offers it: Serves when a node or
// a named outbound stands behind it.
type GateDirection struct {
	ID     uuid.UUID
	Tag    int32
	Serves bool
}

// GateShape is what the subscription's lines of one cascade at its entry are made
// of. Live is enabled and not dead (A-223): a cascade that is not hands out none.
type GateShape struct {
	ID            uuid.UUID
	Live          bool
	AutoProfile   bool
	EntryProtocol *string
	EntryNodeIDs  []uuid.UUID
	Directions    []GateDirection
}

// GateShapeOf gives a cascade's shape for the gate; nil when there is no cascade.
func (r *Reader) GateShapeOf(ctx context.Context, cascade uuid.UUID) (*GateShape, error) {
	rows, err := r.store.queries.GateCascade(ctx, cascade)
	if err != nil {
		return nil, fmt.Errorf("gate cascade: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	dead, err := r.dead(ctx)
	if err != nil {
		return nil, err
	}
	live := rows[0].Enabled
	for _, id := range dead {
		live = live && id != cascade
	}
	out := &GateShape{ID: cascade, Live: live, AutoProfile: rows[0].AutoProfile, EntryProtocol: rows[0].EntryProtocol, EntryNodeIDs: rows[0].EntryNodeIds}
	dirs, err := r.store.queries.GateDirections(ctx, cascade)
	if err != nil {
		return nil, fmt.Errorf("gate directions: %w", err)
	}
	for _, d := range dirs {
		out.Directions = append(out.Directions, GateDirection{ID: d.ID, Tag: d.Tag, Serves: d.Serves})
	}
	return out, nil
}

// ChainOnlyEntry is the entry of a live cascade its users reach only through the
// chain (hysteria, amneziawg): its protocol and its nodes.
type ChainOnlyEntry struct {
	CascadeID uuid.UUID
	Protocol  string
	NodeIDs   []uuid.UUID
}

// ChainOnlyEntries gives every such entry, by cascade.
func (r *Reader) ChainOnlyEntries(ctx context.Context) ([]ChainOnlyEntry, error) {
	dead, err := r.dead(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.store.queries.ChainOnlyEntries(ctx, dead)
	if err != nil {
		return nil, fmt.Errorf("chain-only entries: %w", err)
	}
	out := make([]ChainOnlyEntry, 0, len(rows))
	for _, x := range rows {
		out = append(out, ChainOnlyEntry{CascadeID: x.ID, Protocol: x.EntryProtocol, NodeIDs: x.NodeIds})
	}
	return out, nil
}
