package cascades

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

func saveCreatedMaterials(ctx context.Context, q *sqlcgen.Queries, req TopologyMaterialRequest, materials TopologyMaterials) error {
	return saveTopologyMaterials(ctx, q, req, materials, nil)
}

// Check all planned tunnels, but insert only the ones minted in this transaction.
func saveTopologyMaterials(ctx context.Context, q *sqlcgen.Queries, req TopologyMaterialRequest, materials TopologyMaterials, retained []TunnelMaterial) error {
	complete := materials
	complete.Tunnels = append(retained, materials.Tunnels...)
	if err := validateMaterials(complete); err != nil {
		return fmt.Errorf("validate issued materials: %w", err)
	}
	if err := checkCreateCoverage(req, complete); err != nil {
		return err
	}
	if err := checkTunnelBindingSockets(ctx, q, complete.Tunnels); err != nil {
		return err
	}
	if len(materials.DroppedTunnelIDs) > 0 {
		n, err := q.DropTunnelMaterials(ctx, sqlcgen.DropTunnelMaterialsParams{CascadeID: req.CascadeID, DroppedIds: materials.DroppedTunnelIDs})
		if err != nil {
			return fmt.Errorf("drop cascade tunnels: %w", err)
		}
		if n != int64(len(materials.DroppedTunnelIDs)) {
			return fmt.Errorf("%w: tunnel removal outside cascade or already removed", ErrInvalidWrite)
		}
	}
	for _, h := range materials.Hops {
		n, err := q.SetHopMaterial(ctx, sqlcgen.SetHopMaterialParams{CascadeID: req.CascadeID, Position: int32(h.Position), NodeID: h.NodeID, LinkConfig: h.Config})
		if err != nil {
			return fmt.Errorf("set legacy hop material: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("%w: missing hop for issued material", ErrInvalidWrite)
		}
	}
	for _, l := range materials.Links {
		if err := q.InsertLinkMaterial(ctx, sqlcgen.InsertLinkMaterialParams{
			ID: uuid.New(), CascadeID: req.CascadeID, FromNodeID: l.FromNodeID, ToNodeID: l.ToNodeID,
			DirectionTag: int32(l.DirectionTag), Protocol: l.Protocol, Config: l.Config, Port: int32(l.Port),
		}); err != nil {
			return fmt.Errorf("insert cascade link: %w", err)
		}
	}
	for _, t := range materials.Tunnels {
		if err := q.InsertTunnelMaterial(ctx, sqlcgen.InsertTunnelMaterialParams{
			ID: uuid.New(), CascadeID: req.CascadeID, FromNodeID: t.FromNodeID, ToNodeID: t.ToNodeID,
			Index: int32(t.Index), Port: int32(t.Port), Config: t.Config,
		}); err != nil {
			return fmt.Errorf("insert cascade tunnel: %w", err)
		}
	}
	return nil
}

// Every requested leg, hop and tunnel must be accounted for before jobs are queued.
func checkCreateCoverage(req TopologyMaterialRequest, materials TopologyMaterials) error {
	legs, err := planLegs(req.Positions, req.DirectionPlans)
	if err != nil {
		return err
	}
	if err := requireGREMaterials(req, legs); err != nil {
		return err
	}
	expected := make(map[legKey]legPlan, len(legs))
	underlay := make(map[nodePair]bool)
	for _, leg := range legs {
		expected[leg.key] = leg
		if leg.awg {
			underlay[leg.key.pair] = true
		}
	}
	for _, l := range materials.Links {
		k := legKey{pair: nodePair{l.FromNodeID, l.ToNodeID}, tag: l.DirectionTag}
		leg, ok := expected[k]
		if !ok || leg.port != l.Port || leg.cell != l.Protocol || !matchesCred(l.Config, leg.cell, leg.port) {
			return fmt.Errorf("%w: link material does not match planned leg", ErrInvalidWrite)
		}
		cred := linkmaterial.ParseLinkCred(l.Config)
		if (leg.greMTU > 0 && !linkmaterial.IsGRELinkCred(*cred)) ||
			(leg.greMTU == 0 && (cred.Underlay != "" || linkmaterial.IsGRELinkCred(*cred))) {
			return fmt.Errorf("%w: link material does not match planned underlay", ErrInvalidWrite)
		}
		delete(expected, k)
	}
	for _, t := range materials.Tunnels {
		k := nodePair{t.FromNodeID, t.ToNodeID}
		if !underlay[k] || t.Index < 0 || t.Index > maxTunnelIndex || t.Port != tunnelPortBase+t.Index || linkmaterial.ParseTunnelCred(t.Config) == nil {
			return fmt.Errorf("%w: unexpected tunnel material", ErrInvalidWrite)
		}
		delete(underlay, k)
	}
	if len(expected) != 0 || len(underlay) != 0 {
		return fmt.Errorf("%w: missing link or tunnel material", ErrInvalidWrite)
	}
	legacy, err := planLegacyLegs(req.Mode, req.Hops)
	if err != nil {
		return err
	}
	hops := make(map[uuid.UUID]legacyLeg, len(legacy))
	for _, leg := range legacy {
		hops[leg.owner.NodeID] = leg
	}
	for _, h := range materials.Hops {
		leg, ok := hops[h.NodeID]
		if !ok || leg.owner.Position != h.Position || !matchesCred(h.Config, leg.cell, leg.port) {
			return fmt.Errorf("%w: unexpected hop material", ErrInvalidWrite)
		}
		delete(hops, h.NodeID)
	}
	if len(hops) != 0 {
		return fmt.Errorf("%w: missing hop material", ErrInvalidWrite)
	}
	return nil
}

func matchesCred(raw []byte, cell string, port int) bool {
	cred := linkmaterial.ParseLinkCred(raw)
	return usableLinkMaterial(cred) && cred.Protocol == cell && cred.Port == port
}
