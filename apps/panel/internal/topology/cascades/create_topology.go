package cascades

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

func createTopology(id uuid.UUID, in input.Create) (TopologyMaterialRequest, error) {
	req := TopologyMaterialRequest{CascadeID: id, Mode: in.Mode, Enabled: in.Enabled, EntryPolicyID: in.EntryPolicyID,
		Hops: in.Hops, Positions: in.Positions, Directions: slices.Clone(in.Directions)}
	if len(in.Positions) == 0 && len(in.Hops) == 0 {
		return TopologyMaterialRequest{}, ErrInvalidWrite
	}
	// On create, even an id copied from another cascade denotes a new row.
	for i := range req.Directions {
		req.Directions[i].ID = nil
	}
	plans, _, err := ReconcileDirections(nil, req.Directions, 1)
	if err != nil {
		return TopologyMaterialRequest{}, fmt.Errorf("allocate cascade directions: %w", err)
	}
	req.DirectionPlans = plans
	legs, err := planLegs(req.Positions, plans)
	if err != nil {
		return TopologyMaterialRequest{}, err
	}
	if hasGRELeg(legs) {
		req.Hops = nil
	} else if hops, mode, ok := legacyProjection(req.Positions, req.Directions); ok {
		req.Hops, req.Mode = hops, mode
	} else if len(req.Positions) != 0 {
		// A pool has no single-hop rollback representation.
		req.Hops = nil
	}
	if _, err := planLegacyLegs(req.Mode, req.Hops); err != nil {
		return TopologyMaterialRequest{}, err
	}
	return req, nil
}

// legacyProjection keeps the rollback rows for v4 layouts that the original
// chain or balancer can express (foldPositionsIntoHops in Fastify).
func legacyProjection(positions []input.Position, directions []input.Direction) ([]input.Hop, string, bool) {
	if len(positions) == 0 || len(directions) == 0 || (len(positions) > 1 && len(directions) > 1) {
		return nil, "", false
	}
	hops := make([]input.Hop, len(positions), len(positions)+len(directions))
	for _, p := range positions {
		if len(p.NodeIDs) != 1 || quicCell(p.LinkProtocol) {
			return nil, "", false
		}
		hops[p.Position] = input.Hop{NodeID: p.NodeIDs[0], Position: p.Position, EntryProtocol: p.EntryProtocol, LinkProtocol: p.LinkProtocol}
	}
	for _, d := range directions {
		if len(d.NodeIDs) != 1 || quicCell(d.LinkProtocol) {
			return nil, "", false
		}
		hops = append(hops, input.Hop{NodeID: d.NodeIDs[0], Position: len(hops)})
	}
	mode := "chain"
	if len(directions) > 1 {
		mode = "balancer"
	}
	return hops, mode, true
}

func quicCell(cell *string) bool {
	return cell != nil && (*cell == "tuic" || *cell == "hy2")
}

func topologyMembers(req TopologyMaterialRequest) []uuid.UUID {
	nodes := make([]uuid.UUID, 0, len(req.Hops))
	for _, h := range req.Hops {
		nodes = append(nodes, h.NodeID)
	}
	for _, p := range req.Positions {
		nodes = append(nodes, p.NodeIDs...)
	}
	for _, d := range req.Directions {
		nodes = append(nodes, d.NodeIDs...)
	}
	return uniqueTopologyNodes(nodes)
}

func uniqueTopologyNodes(nodes []uuid.UUID) []uuid.UUID {
	slices.SortFunc(nodes, func(a, b uuid.UUID) int { return cmp.Compare(a.String(), b.String()) })
	return slices.Compact(nodes)
}

func insertTopology(ctx context.Context, q *sqlcgen.Queries, req TopologyMaterialRequest, in input.Create) error {
	if err := q.InsertCascade(ctx, sqlcgen.InsertCascadeParams{
		ID: req.CascadeID, Name: in.Name, Mode: req.Mode, Enabled: req.Enabled, HideHopsFromSub: in.HideHopsFromSub,
		AutoProfile: in.AutoProfile, EntryPolicyID: req.EntryPolicyID, NextDirectionTag: int32(len(req.DirectionPlans) + 1),
	}); err != nil {
		return fmt.Errorf("insert cascade: %w", err)
	}
	for _, h := range req.Hops {
		if err := q.InsertHop(ctx, sqlcgen.InsertHopParams{
			ID: uuid.New(), CascadeID: req.CascadeID, NodeID: h.NodeID, Position: int32(h.Position),
			EntryProtocol: h.EntryProtocol, LinkProtocol: h.LinkProtocol,
		}); err != nil {
			return fmt.Errorf("insert cascade hop: %w", err)
		}
	}
	for _, p := range req.Positions {
		params, err := marshalLegParams(p.LinkParams)
		if err != nil {
			return err
		}
		id := uuid.New()
		if err := q.InsertPosition(ctx, sqlcgen.InsertPositionParams{
			ID: id, CascadeID: req.CascadeID, Position: int32(p.Position),
			EntryProtocol: p.EntryProtocol, LinkProtocol: p.LinkProtocol, LinkParams: params,
		}); err != nil {
			return fmt.Errorf("insert cascade position: %w", err)
		}
		for _, node := range p.NodeIDs {
			if err := q.AttachPositionNode(ctx, sqlcgen.AttachPositionNodeParams{PositionID: id, NodeID: node}); err != nil {
				return fmt.Errorf("attach cascade position node: %w", err)
			}
		}
	}
	for _, d := range req.DirectionPlans {
		if err := insertDirection(ctx, q, req.CascadeID, d, int32(linkPortBase+len(req.Positions)-1)); err != nil {
			return err
		}
	}
	return nil
}

func insertDirection(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, plan DirectionPlan, port int32) error {
	d := plan.Input
	row := sqlcgen.InsertDirectionParams{ID: plan.ID, CascadeID: id, Tag: int32(plan.Tag), CountryCode: d.CountryCode, OutboundID: d.OutboundID}
	if d.OutboundID == nil {
		params, err := marshalLegParams(d.LinkParams)
		if err != nil {
			return err
		}
		row.LinkPort, row.LinkProtocol, row.LinkParams = &port, d.LinkProtocol, params
	}
	if err := q.InsertDirection(ctx, row); err != nil {
		return fmt.Errorf("insert cascade direction: %w", err)
	}
	for _, node := range d.NodeIDs {
		if err := q.AttachDirectionNode(ctx, sqlcgen.AttachDirectionNodeParams{DirectionID: plan.ID, NodeID: node}); err != nil {
			return fmt.Errorf("attach cascade direction node: %w", err)
		}
	}
	return nil
}

func marshalLegParams(p *input.LinkParams) ([]byte, error) {
	if p == nil {
		return nil, nil
	}
	data, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("encode cascade leg parameters: %w", err)
	}
	return data, nil
}
