package cascades

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

func (w *Writer) updateTopology(ctx context.Context, id uuid.UUID, in input.Update) error {
	if err := beginCascadeTx(ctx, w.db, func(tx cascadeTx) error {
		q := sqlcgen.New(tx)
		if _, err := q.LockCascade(ctx, id); err != nil {
			if cascadeNoRows(err) {
				return ErrNoRow
			}
			return fmt.Errorf("lock cascade: %w", err)
		}
		row, err := q.CascadeByID(ctx, id)
		if cascadeNoRows(err) {
			return ErrNoRow
		}
		if err != nil {
			return fmt.Errorf("read cascade row: %w", err)
		}
		parts, err := NewDBStore(tx).Parts(ctx, []uuid.UUID{id})
		if err != nil {
			return fmt.Errorf("read cascade topology: %w", err)
		}
		req, err := updateRequest(id, cascadeUpdateRow{Mode: row.Mode, Enabled: row.Enabled, EntryPolicyID: row.EntryPolicyID, NextDirectionTag: row.NextDirectionTag}, parts[id], in)
		if err != nil {
			return &invalidCreateInput{cause: err}
		}
		if w.deps.ManagedDirections != nil {
			managed, err := w.deps.ManagedDirections(ctx, tx, id)
			if err != nil {
				return err
			}
			if err = preserveRegionalPools(managed, parts[id], req); err != nil {
				return err
			}
		}
		if err = w.deps.Gates.Validate(ctx, tx, req); err != nil {
			return fmt.Errorf("validate cascade topology: %w", err)
		}
		return w.writeTopology(ctx, tx, parts[id], in, req)
	}); err != nil {
		return fmt.Errorf("update cascade topology transaction: %w", err)
	}
	return nil
}

// writeTopology persists a validated change and the complete set of sync
// jobs in the transaction that locked and read the old topology.
func (w *Writer) writeTopology(ctx context.Context, tx cascadeTx, old Parts, in input.Update, req TopologyMaterialRequest) error {
	id := req.CascadeID
	q := sqlcgen.New(tx)
	materials, err := w.deps.Materials.Issue(ctx, tx, req)
	if err != nil {
		return fmt.Errorf("issue cascade topology materials: %w", err)
	}
	if err = replaceTopologyRows(ctx, tx, q, req, materials); err != nil {
		return fmt.Errorf("replace cascade topology: %w", err)
	}
	// The cursor includes past allocations, even after the highest
	// numbered direction disappears from the requested topology.
	if err = q.UpdateCascadeFields(ctx, sqlcgen.UpdateCascadeFieldsParams{
		NameSet: in.Name != "", Name: in.Name,
		EnabledSet: in.EnabledSet, Enabled: in.Enabled,
		ModeSet: in.ModeSet, Mode: in.Mode,
		HideHopsFromSubSet: in.HideHopsFromSubSet, HideHopsFromSub: in.HideHopsFromSub,
		AutoProfileSet: in.AutoProfileSet, AutoProfile: in.AutoProfile,
		EntryPolicySet: in.EntryPolicySet, EntryPolicyID: req.EntryPolicyID,
		NextDirectionTagSet: len(req.DirectionPlans) > 0 || len(old.Directions) > 0, NextDirectionTag: req.nextDirectionTag,
		ID: id,
	}); err != nil {
		return fmt.Errorf("update cascade fields: %w", err)
	}
	if err := reconcileEditedGRE(ctx, tx, q, req, old); err != nil {
		return err
	}
	for _, n := range updatedTopologyMembers(old, req) {
		if err = w.deps.Effects.EnqueueInboundSync(ctx, tx, n); err != nil {
			return fmt.Errorf("enqueue cascade inbound sync: %w", err)
		}
	}
	return nil
}

type cascadeUpdateRow struct {
	Mode             string
	Enabled          bool
	EntryPolicyID    *uuid.UUID
	NextDirectionTag int32
}

func updateRequest(id uuid.UUID, row cascadeUpdateRow, old Parts, in input.Update) (TopologyMaterialRequest, error) {
	hops := in.Hops
	if !in.HopsSet {
		for _, h := range old.Hops {
			hops = append(hops, input.Hop{NodeID: h.NodeID, Position: int(h.Position), EntryProtocol: h.EntryProtocol, LinkProtocol: h.LinkProtocol})
		}
	}
	positions := slices.Clone(in.Positions)
	if !in.PositionsSet {
		for _, p := range old.Positions {
			var lp input.LinkParams
			_ = json.Unmarshal(p.LinkParams, &lp)
			positions = append(positions, input.Position{NodeIDs: p.NodeIDs, Position: int(p.Position), EntryProtocol: p.EntryProtocol, LinkProtocol: p.LinkProtocol, LinkParams: &lp})
		}
	} else {
		saved := make(map[int][]byte, len(old.Positions))
		for _, p := range old.Positions {
			saved[int(p.Position)] = p.LinkParams
		}
		for i := range positions {
			p := &positions[i]
			p.LinkParams = preserveGRELinkParams(saved[p.Position], p.LinkParams, p.LinkParamsSet)
		}
	}
	directions := slices.Clone(in.Directions)
	if !in.DirectionsSet {
		for _, d := range old.Directions {
			id := d.ID
			var lp input.LinkParams
			_ = json.Unmarshal(d.LinkParams, &lp)
			directions = append(directions, input.Direction{ID: &id, CountryCode: d.CountryCode, NodeIDs: d.NodeIDs, OutboundID: d.OutboundID, LinkProtocol: d.LinkProtocol, LinkParams: &lp})
		}
	} else {
		saved := make(map[uuid.UUID][]byte, len(old.Directions))
		for _, d := range old.Directions {
			saved[d.ID] = d.LinkParams
		}
		for i := range directions {
			d := &directions[i]
			if d.ID != nil {
				d.LinkParams = preserveGRELinkParams(saved[*d.ID], d.LinkParams, d.LinkParamsSet)
			}
		}
	}
	plans, next, err := ReconcileDirections(old.Directions, directions, int(row.NextDirectionTag))
	if err != nil {
		return TopologyMaterialRequest{}, err
	}
	legs, err := planLegs(positions, plans)
	if err != nil {
		return TopologyMaterialRequest{}, err
	}
	mode := row.Mode
	if in.ModeSet {
		mode = in.Mode
	}
	if hasGRELeg(legs) {
		hops = nil
	} else if hs, m, ok := legacyProjection(positions, directions); ok {
		hops, mode = hs, m
	} else if len(positions) != 0 {
		// Never keep a stale single-exit path when a pool replaces it.
		hops = nil
	}
	if _, err = planLegacyLegs(mode, hops); err != nil {
		return TopologyMaterialRequest{}, err
	}
	ep := row.EntryPolicyID
	if in.EntryPolicySet {
		ep = in.EntryPolicyID
	}
	enabled := row.Enabled
	if in.EnabledSet {
		enabled = in.Enabled
	}
	return TopologyMaterialRequest{CascadeID: id, Mode: mode, Enabled: enabled, EntryPolicyID: ep, Hops: hops, Positions: positions, Directions: directions, DirectionPlans: plans, nextDirectionTag: int32(next)}, nil
}

// Legacy reads omit GRE MTU. Keep the saved options when an existing GRE
// leg is untouched, and the saved MTU when its update still selects GRE.
func preserveGRELinkParams(raw []byte, requested *input.LinkParams, present bool) *input.LinkParams {
	if (requested == nil && present) ||
		(requested != nil && (materialString(requested.Underlay) != "gre" || requested.GREMTU != nil)) {
		return requested
	}
	var saved input.LinkParams
	if json.Unmarshal(raw, &saved) != nil || materialString(saved.Underlay) != "gre" {
		return requested
	}
	if requested == nil {
		return &saved
	}
	updated := *requested
	updated.GREMTU = saved.GREMTU
	return &updated
}

func replaceTopologyRows(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, req TopologyMaterialRequest, m TopologyMaterials) error {
	if err := validateMaterials(m); err != nil {
		return err
	}
	if err := q.DeleteCascadeLinks(ctx, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade links: %w", err)
	}
	// The issuer returns inserts only. Existing compatible tunnel rows
	// must keep their IDs, indexes and keys across a direction change.
	stored, err := readTunnels(ctx, q, req.CascadeID)
	if err != nil {
		return err
	}
	legs, err := planLegs(req.Positions, req.DirectionPlans)
	if err != nil {
		return err
	}
	_, dropped := tunnelChanges(legs, stored)
	if !slices.Equal(dropped, m.DroppedTunnelIDs) {
		return fmt.Errorf("%w: tunnel removals differ from locked topology", ErrInvalidWrite)
	}
	var retained []TunnelMaterial
	for _, row := range stored {
		if !slices.Contains(dropped, row.id) {
			retained = append(retained, TunnelMaterial{FromNodeID: row.pair.from, ToNodeID: row.pair.to, Index: row.index, Port: row.port, Config: row.config})
		}
	}
	if err := q.DeleteCascadeHops(ctx, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade hops: %w", err)
	}
	if err := q.DeleteCascadePositionNodes(ctx, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade position nodes: %w", err)
	}
	if err := q.DeleteCascadePositions(ctx, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade positions: %w", err)
	}
	if err := q.DeleteCascadeDirectionNodes(ctx, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade direction nodes: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(req.DirectionPlans))
	for _, p := range req.DirectionPlans {
		ids = append(ids, p.ID)
	}
	if err := q.DeleteCascadeDirectionsExcept(ctx, sqlcgen.DeleteCascadeDirectionsExceptParams{CascadeID: req.CascadeID, KeepIds: ids}); err != nil {
		return fmt.Errorf("delete cascade directions: %w", err)
	}
	for _, h := range req.Hops {
		if err := q.InsertHop(ctx, sqlcgen.InsertHopParams{ID: uuid.New(), CascadeID: req.CascadeID, NodeID: h.NodeID, Position: int32(h.Position), EntryProtocol: h.EntryProtocol, LinkProtocol: h.LinkProtocol}); err != nil {
			return fmt.Errorf("insert cascade hop: %w", err)
		}
	}
	for _, p := range req.Positions {
		b, err := marshalLegParams(p.LinkParams)
		if err != nil {
			return err
		}
		pid := uuid.New()
		if err = q.InsertPosition(ctx, sqlcgen.InsertPositionParams{ID: pid, CascadeID: req.CascadeID, Position: int32(p.Position), EntryProtocol: p.EntryProtocol, LinkProtocol: p.LinkProtocol, LinkParams: b}); err != nil {
			return fmt.Errorf("insert cascade position: %w", err)
		}
		for _, n := range p.NodeIDs {
			if err = q.AttachPositionNode(ctx, sqlcgen.AttachPositionNodeParams{PositionID: pid, NodeID: n}); err != nil {
				return fmt.Errorf("attach cascade position node: %w", err)
			}
		}
	}
	for _, p := range req.DirectionPlans {
		b, _ := marshalLegParams(p.Input.LinkParams)
		if err := q.UpsertCascadeDirection(ctx, sqlcgen.UpsertCascadeDirectionParams{ID: p.ID, CascadeID: req.CascadeID, Tag: int32(p.Tag), CountryCode: p.Input.CountryCode, OutboundID: p.Input.OutboundID, LinkProtocol: p.Input.LinkProtocol, LinkParams: b}); err != nil {
			return fmt.Errorf("save cascade direction: %w", err)
		}
		for _, n := range p.Input.NodeIDs {
			if err := q.AttachDirectionNode(ctx, sqlcgen.AttachDirectionNodeParams{DirectionID: p.ID, NodeID: n}); err != nil {
				return fmt.Errorf("attach cascade direction node: %w", err)
			}
		}
	}
	return saveTopologyMaterials(ctx, q, req, m, retained)
}

// Removed nodes must also receive a new drawing to clear the old cascade.
func updatedTopologyMembers(old Parts, req TopologyMaterialRequest) []uuid.UUID {
	nodes := topologyMembers(req)
	for _, h := range old.Hops {
		nodes = append(nodes, h.NodeID)
	}
	for _, p := range old.Positions {
		nodes = append(nodes, p.NodeIDs...)
	}
	for _, d := range old.Directions {
		nodes = append(nodes, d.NodeIDs...)
	}
	for _, t := range old.Tunnels {
		nodes = append(nodes, t.FromNodeID, t.ToNodeID)
	}
	for _, l := range old.Links {
		nodes = append(nodes, l.FromNodeID, l.ToNodeID)
	}
	return uniqueTopologyNodes(nodes)
}
