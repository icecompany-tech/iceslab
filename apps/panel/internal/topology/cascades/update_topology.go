package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	"github.com/jackc/pgx/v5"
)

func (w *Writer) updateTopology(ctx context.Context, id uuid.UUID, in input.Update) error {
	if err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		var locked uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM cascades WHERE id=$1 FOR UPDATE`, id).Scan(&locked); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoRow
			}
			return fmt.Errorf("lock cascade: %w", err)
		}
		row, err := q.CascadeByID(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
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
		if err = w.deps.Gates.Validate(ctx, tx, req); err != nil {
			return fmt.Errorf("validate cascade topology: %w", err)
		}
		materials, err := w.deps.Materials.Issue(ctx, tx, req)
		if err != nil {
			return fmt.Errorf("issue cascade topology materials: %w", err)
		}
		if err = replaceTopologyRows(ctx, tx, q, req, materials); err != nil {
			return fmt.Errorf("replace cascade topology: %w", err)
		}
		sets := []string{"updated_at=now()"}
		args := []any{id}
		add := func(c string, v any) {
			args = append(args, v)
			sets = append(sets, fmt.Sprintf("%s=$%d", c, len(args)))
		}
		if in.Name != "" {
			add("name", in.Name)
		}
		if in.EnabledSet {
			add("enabled", in.Enabled)
		}
		if in.ModeSet {
			add("mode", in.Mode)
		}
		if in.HideHopsFromSubSet {
			add("hide_hops_from_sub", in.HideHopsFromSub)
		}
		if in.AutoProfileSet {
			add("auto_profile", in.AutoProfile)
		}
		if in.EntryPolicySet {
			add("entry_policy_id", req.EntryPolicyID)
		}
		if len(req.DirectionPlans) > 0 {
			next := int32(1)
			for _, plan := range req.DirectionPlans {
				if candidate := int32(plan.Tag + 1); candidate > next {
					next = candidate
				}
			}
			add("next_direction_tag", next)
		}
		if _, err = tx.Exec(ctx, "UPDATE cascades SET "+strings.Join(sets, ",")+" WHERE id=$1", args...); err != nil {
			return fmt.Errorf("update cascade fields: %w", err)
		}
		for _, n := range updatedTopologyMembers(parts[id], req) {
			if err = w.deps.Effects.EnqueueInboundSync(ctx, tx, n); err != nil {
				return fmt.Errorf("enqueue cascade inbound sync: %w", err)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("update cascade topology transaction: %w", err)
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
	positions := in.Positions
	if !in.PositionsSet {
		for _, p := range old.Positions {
			var lp input.LinkParams
			_ = json.Unmarshal(p.LinkParams, &lp)
			positions = append(positions, input.Position{NodeIDs: p.NodeIDs, Position: int(p.Position), EntryProtocol: p.EntryProtocol, LinkProtocol: p.LinkProtocol, LinkParams: &lp})
		}
	}
	directions := in.Directions
	if !in.DirectionsSet {
		for _, d := range old.Directions {
			id := d.ID
			var lp input.LinkParams
			_ = json.Unmarshal(d.LinkParams, &lp)
			directions = append(directions, input.Direction{ID: &id, CountryCode: d.CountryCode, NodeIDs: d.NodeIDs, OutboundID: d.OutboundID, LinkProtocol: d.LinkProtocol, LinkParams: &lp})
		}
	}
	plans, _, err := ReconcileDirections(old.Directions, directions, int(row.NextDirectionTag))
	if err != nil {
		return TopologyMaterialRequest{}, err
	}
	if _, err = planLegs(positions, plans); err != nil {
		return TopologyMaterialRequest{}, err
	}
	mode := row.Mode
	if in.ModeSet {
		mode = in.Mode
	}
	if hs, m, ok := legacyProjection(positions, directions); ok {
		hops, mode = hs, m
	}
	if _, err = planLegacyLegs(mode, hops); err != nil {
		return TopologyMaterialRequest{}, err
	}
	ep := row.EntryPolicyID
	if in.EntryPolicySet {
		ep = in.EntryPolicyID
	}
	return TopologyMaterialRequest{CascadeID: id, Mode: mode, Enabled: row.Enabled, EntryPolicyID: ep, Hops: hops, Positions: positions, Directions: directions, DirectionPlans: plans}, nil
}

func replaceTopologyRows(ctx context.Context, tx pgx.Tx, q *sqlcgen.Queries, req TopologyMaterialRequest, m TopologyMaterials) error {
	if err := validateMaterials(m); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM cascade_links WHERE cascade_id=$1`, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade links: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM cascade_tunnels WHERE cascade_id=$1`, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade tunnels: %w", err)
	}
	// All old tunnel rows were removed above. The issuer's dropped list is
	// meaningful when updating in place, but must not be replayed against an
	// already-empty table or a valid update would fail its row-count check.
	m.DroppedTunnelIDs = nil
	if _, err := tx.Exec(ctx, `DELETE FROM cascade_hops WHERE cascade_id=$1`, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade hops: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM cascade_position_nodes WHERE position_id IN (SELECT id FROM cascade_positions WHERE cascade_id=$1)`, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade position nodes: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM cascade_positions WHERE cascade_id=$1`, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade positions: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM cascade_direction_nodes WHERE direction_id IN (SELECT id FROM cascade_directions WHERE cascade_id=$1)`, req.CascadeID); err != nil {
		return fmt.Errorf("delete cascade direction nodes: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(req.DirectionPlans))
	for _, p := range req.DirectionPlans {
		ids = append(ids, p.ID)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM cascade_directions WHERE cascade_id=$1 AND NOT (id=ANY($2::uuid[]))`, req.CascadeID, ids); err != nil {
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
		if _, err := tx.Exec(ctx, `INSERT INTO cascade_directions(id,cascade_id,tag,country_code,outbound_id,link_protocol,link_params) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(id) DO UPDATE SET tag=EXCLUDED.tag,country_code=EXCLUDED.country_code,outbound_id=EXCLUDED.outbound_id,link_protocol=EXCLUDED.link_protocol,link_params=EXCLUDED.link_params`, p.ID, req.CascadeID, p.Tag, p.Input.CountryCode, p.Input.OutboundID, p.Input.LinkProtocol, b); err != nil {
			return fmt.Errorf("save cascade direction: %w", err)
		}
		for _, n := range p.Input.NodeIDs {
			if err := q.AttachDirectionNode(ctx, sqlcgen.AttachDirectionNodeParams{DirectionID: p.ID, NodeID: n}); err != nil {
				return fmt.Errorf("attach cascade direction node: %w", err)
			}
		}
	}
	return saveCreatedMaterials(ctx, q, req, m)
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
