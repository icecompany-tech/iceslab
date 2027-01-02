package cascades

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ActiveGREEndpoint renders the requested end of a live, two-ended GRE lease.
// The caller supplies both generations observed over mTLS and the topology
// read snapshot. The time boundary applies to the lease and both proofs.
func (s *DBStore) ActiveGREEndpoint(ctx context.Context, cascade, from, to, node uuid.UUID, tag int32, observed GREGenerations, at time.Time) (wire.ChainGRETunnel, time.Time, error) {
	if cascade == uuid.Nil || from == uuid.Nil || to == uuid.Nil || from == to ||
		(node != from && node != to) || tag < 1 || !observed.valid() || at.IsZero() {
		return wire.ChainGRETunnel{}, time.Time{}, ErrInvalidWrite
	}
	leg, err := s.currentGRELeg(ctx, cascade, from, to, tag)
	if err != nil {
		return wire.ChainGRETunnel{}, time.Time{}, err
	}
	allocations, err := s.GREAllocations(ctx, cascade)
	if err != nil {
		return wire.ChainGRETunnel{}, time.Time{}, err
	}
	for _, a := range allocations {
		if a.From != from || a.To != to || a.Withdrawn || a.MTU != int32(leg.greMTU) {
			continue
		}
		raw, err := s.queries.ReadGREAttempt(ctx, a.LinkID)
		if cascadeNoRows(err) {
			return wire.ChainGRETunnel{}, time.Time{}, ErrGREMaterialChanged
		}
		if err != nil {
			return wire.ChainGRETunnel{}, time.Time{}, fmt.Errorf("read GRE lease: %w", err)
		}
		var attempt greAttemptState
		if err := json.Unmarshal(raw, &attempt); err != nil {
			return wire.ChainGRETunnel{}, time.Time{}, fmt.Errorf("decode GRE lease: %w", err)
		}
		if attempt.linkProtocol() != leg.cell {
			return wire.ChainGRETunnel{}, time.Time{}, ErrGREMaterialChanged
		}
		return activeGREEndpoint(a, attempt, node, observed, at)
	}
	return wire.ChainGRETunnel{}, time.Time{}, ErrGREMaterialChanged
}

func (s *DBStore) currentGRELeg(ctx context.Context, cascade, from, to uuid.UUID, tag int32) (legPlan, error) {
	row, err := s.queries.CascadeByID(ctx, cascade)
	if cascadeNoRows(err) || (err == nil && !row.Enabled) {
		return legPlan{}, ErrGREMaterialChanged
	}
	if err != nil {
		return legPlan{}, fmt.Errorf("read GRE cascade: %w", err)
	}
	parts, err := s.Parts(ctx, []uuid.UUID{cascade})
	if err != nil {
		return legPlan{}, err
	}
	return plannedGRELeg(parts[cascade], legKey{pair: nodePair{from, to}, tag: int(tag)})
}

func plannedGRELeg(parts Parts, key legKey) (legPlan, error) {
	// Also require a concrete persisted forwarding leg with this direction.
	for _, l := range parts.Links {
		if (legKey{pair: nodePair{l.FromNodeID, l.ToNodeID}, tag: int(l.DirectionTag)}) == key {
			return planStoredGRELeg(parts, key)
		}
	}
	return legPlan{}, ErrGREMaterialChanged
}

func planStoredGRELeg(parts Parts, key legKey) (legPlan, error) {
	positions := make([]input.Position, 0, len(parts.Positions))
	for _, p := range parts.Positions {
		var params *input.LinkParams
		if len(p.LinkParams) != 0 {
			if err := json.Unmarshal(p.LinkParams, &params); err != nil {
				return legPlan{}, fmt.Errorf("decode GRE position parameters: %w", err)
			}
		}
		positions = append(positions, input.Position{NodeIDs: p.NodeIDs, Position: int(p.Position),
			EntryProtocol: p.EntryProtocol, LinkProtocol: p.LinkProtocol, LinkParams: params})
	}
	directions := make([]DirectionPlan, 0, len(parts.Directions))
	for _, d := range parts.Directions {
		var params *input.LinkParams
		if len(d.LinkParams) != 0 {
			if err := json.Unmarshal(d.LinkParams, &params); err != nil {
				return legPlan{}, fmt.Errorf("decode GRE direction parameters: %w", err)
			}
		}
		directions = append(directions, DirectionPlan{ID: d.ID, Tag: int(d.Tag), Input: input.Direction{
			NodeIDs: d.NodeIDs, OutboundID: d.OutboundID, LinkProtocol: d.LinkProtocol, LinkParams: params,
		}})
	}
	legs, err := planLegs(positions, directions)
	if err != nil {
		return legPlan{}, err
	}
	for _, l := range legs {
		if l.key == key && l.greMTU > 0 && validGREProtocol(l.cell) {
			return l, nil
		}
	}
	return legPlan{}, ErrGREMaterialChanged
}

func activeGREEndpoint(a GREAllocation, s greAttemptState, node uuid.UUID, observed GREGenerations, at time.Time) (wire.ChainGRETunnel, time.Time, error) {
	if s.Handover != nil && s.Handover.ActivationSent != [2]bool{} {
		return wire.ChainGRETunnel{}, time.Time{}, ErrGREMaterialChanged
	}
	if a.Withdrawn || s.Allocation != a || s.Revision != a.Revision ||
		s.ID == uuid.Nil || !observed.valid() || s.Generations != observed || s.Phase != wire.GREActivated ||
		!s.current(at) || !at.Before(s.intentDeadline()) {
		return wire.ChainGRETunnel{}, time.Time{}, ErrGREMaterialChanged
	}
	expires := s.Deadline
	if s.intentDeadline().Before(expires) {
		expires = s.intentDeadline()
	}
	for i, ack := range s.Acks {
		if ack == nil || ack.Phase != wire.GREActivated || ack.GREIdentity != s.identity(i) {
			return wire.ChainGRETunnel{}, time.Time{}, ErrGREMaterialChanged
		}
		if ack.ExpiresAt.Before(expires) {
			expires = *ack.ExpiresAt
		}
	}
	material, err := a.GREMaterials(node)
	if err != nil {
		return wire.ChainGRETunnel{}, time.Time{}, err
	}
	return material, expires, nil
}
