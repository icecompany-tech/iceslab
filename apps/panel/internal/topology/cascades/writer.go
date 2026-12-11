package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

var ErrInvalidWrite = errors.New("invalid cascade write")

const linkPortBase = 24000

var cascadeMaterialProtocols = map[string]struct{}{
	"vless": {}, "shadowsocks": {}, "hy2": {}, "tuic": {},
}

func validCascadePort(port int) bool { return port >= 1 && port <= 65535 }

func validJSONConfig(raw []byte) bool {
	if len(raw) == 0 || !json.Valid(raw) {
		return false
	}
	var object map[string]any
	return json.Unmarshal(raw, &object) == nil && object != nil
}

func validateMaterials(materials TopologyMaterials) error {
	seen := make(map[string]struct{}, len(materials.Links))
	for _, link := range materials.Links {
		if link.FromNodeID == uuid.Nil || link.ToNodeID == uuid.Nil || link.FromNodeID == link.ToNodeID || link.DirectionTag < 1 || link.DirectionTag > input.MaxDirectionTag || !validCascadePort(link.Port) || !validJSONConfig(link.Config) {
			return ErrInvalidWrite
		}
		if _, ok := cascadeMaterialProtocols[link.Protocol]; !ok {
			return fmt.Errorf("unsupported cascade material protocol %q", link.Protocol)
		}
		key := fmt.Sprintf("%s/%s/%d", link.FromNodeID, link.ToNodeID, link.DirectionTag)
		if _, ok := seen[key]; ok {
			return fmt.Errorf("duplicate cascade link material %s", key)
		}
		seen[key] = struct{}{}
	}
	seen = make(map[string]struct{}, len(materials.Tunnels))
	for _, tunnel := range materials.Tunnels {
		if tunnel.FromNodeID == uuid.Nil || tunnel.ToNodeID == uuid.Nil || tunnel.FromNodeID == tunnel.ToNodeID || tunnel.Index < 0 || !validCascadePort(tunnel.Port) || !validJSONConfig(tunnel.Config) {
			return ErrInvalidWrite
		}
		key := fmt.Sprintf("%s/%s", tunnel.FromNodeID, tunnel.ToNodeID)
		if _, ok := seen[key]; ok {
			return fmt.Errorf("duplicate cascade tunnel material %s", key)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// Create persists the topology and all issuer-produced material atomically.
// The issuer is called only after topology rows exist, so it may validate FKs
// and derive credentials from the allocated cascade id. No event is published
// before the transaction commits.
func (w *Writer) Create(ctx context.Context, in input.Create) (uuid.UUID, error) {
	if w == nil || w.db == nil || w.deps.Materials == nil || in.Name == "" {
		return uuid.Nil, ErrInvalidWrite
	}
	if len(in.Hops) == 0 && (len(in.Positions) == 0 || len(in.Directions) == 0) {
		return uuid.Nil, ErrInvalidWrite
	}
	id := uuid.New()
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		request := TopologyMaterialRequest{CascadeID: id, Mode: in.Mode, Positions: in.Positions, Directions: in.Directions, Hops: in.Hops}
		if w.deps.Gates != nil {
			if err := w.deps.Gates.Validate(ctx, tx, request); err != nil {
				return fmt.Errorf("validate cascade topology: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO cascades (id,name,enabled,mode,hide_hops_from_sub,auto_profile,entry_policy_id,updated_at,next_direction_tag) VALUES ($1,$2,$3,$4,$5,$6,$7,CURRENT_TIMESTAMP,$8)`, id, in.Name, in.Enabled, in.Mode, in.HideHopsFromSub, in.AutoProfile, in.EntryPolicyID, len(in.Directions)+1); err != nil {
			return fmt.Errorf("insert cascade: %w", err)
		}
		if len(in.Hops) > 0 {
			for _, h := range in.Hops {
				if _, err := tx.Exec(ctx, `INSERT INTO cascade_hops (id,cascade_id,node_id,position,entry_protocol,link_protocol) VALUES ($1,$2,$3,$4,$5,$6)`, uuid.New(), id, h.NodeID, h.Position, h.EntryProtocol, h.LinkProtocol); err != nil {
					return fmt.Errorf("insert cascade hop: %w", err)
				}
			}
		} else {
			directionPort := linkPortBase
			if len(in.Positions) > 1 {
				directionPort += len(in.Positions) - 1
			}
			for _, p := range in.Positions {
				positionID := uuid.New()
				params, err := json.Marshal(p.LinkParams)
				if err != nil {
					return fmt.Errorf("marshal position params: %w", err)
				}
				if p.LinkParams == nil {
					params = nil
				}
				if _, err := tx.Exec(ctx, `INSERT INTO cascade_positions (id,cascade_id,position,entry_protocol,link_protocol,link_params) VALUES ($1,$2,$3,$4,$5,$6)`, positionID, id, p.Position, p.EntryProtocol, p.LinkProtocol, params); err != nil {
					return fmt.Errorf("insert cascade position: %w", err)
				}
				for _, nodeID := range p.NodeIDs {
					if _, err := tx.Exec(ctx, `INSERT INTO cascade_position_nodes (position_id,node_id) VALUES ($1,$2)`, positionID, nodeID); err != nil {
						return fmt.Errorf("insert position node: %w", err)
					}
				}
			}
			for tag, d := range in.Directions {
				directionID := uuid.New()
				params, err := json.Marshal(d.LinkParams)
				if err != nil {
					return fmt.Errorf("marshal direction params: %w", err)
				}
				if d.LinkParams == nil {
					params = nil
				}
				if _, err := tx.Exec(ctx, `INSERT INTO cascade_directions (id,cascade_id,tag,country_code,link_protocol,link_params,link_port,outbound_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, directionID, id, tag+1, d.CountryCode, d.LinkProtocol, params, directionPort, d.OutboundID); err != nil {
					return fmt.Errorf("insert cascade direction: %w", err)
				}
				for _, nodeID := range d.NodeIDs {
					if _, err := tx.Exec(ctx, `INSERT INTO cascade_direction_nodes (direction_id,node_id) VALUES ($1,$2)`, directionID, nodeID); err != nil {
						return fmt.Errorf("insert direction node: %w", err)
					}
				}
			}
		}
		materials, err := w.deps.Materials.Issue(ctx, tx, request)
		if err != nil {
			return fmt.Errorf("issue cascade material: %w", err)
		}
		if err := validateMaterials(materials); err != nil {
			return fmt.Errorf("validate cascade material: %w", err)
		}
		for _, link := range materials.Links {
			if _, err := tx.Exec(ctx, `INSERT INTO cascade_links (id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, uuid.New(), id, link.FromNodeID, link.ToNodeID, link.DirectionTag, link.Protocol, link.Config, link.Port); err != nil {
				return fmt.Errorf("insert cascade link: %w", err)
			}
		}
		for _, tunnel := range materials.Tunnels {
			if _, err := tx.Exec(ctx, `INSERT INTO cascade_tunnels (id,cascade_id,from_node_id,to_node_id,index,port,config) VALUES ($1,$2,$3,$4,$5,$6,$7)`, uuid.New(), id, tunnel.FromNodeID, tunnel.ToNodeID, tunnel.Index, tunnel.Port, tunnel.Config); err != nil {
				return fmt.Errorf("insert cascade tunnel: %w", err)
			}
		}
		if w.deps.Effects != nil {
			members := make(map[uuid.UUID]struct{})
			for _, h := range in.Hops {
				members[h.NodeID] = struct{}{}
			}
			for _, p := range in.Positions {
				for _, n := range p.NodeIDs {
					members[n] = struct{}{}
				}
			}
			for _, d := range in.Directions {
				for _, n := range d.NodeIDs {
					members[n] = struct{}{}
				}
			}
			nodes := make([]uuid.UUID, 0, len(members))
			for nodeID := range members {
				nodes = append(nodes, nodeID)
			}
			sort.Slice(nodes, func(i, j int) bool { return nodes[i].String() < nodes[j].String() })
			for _, nodeID := range nodes {
				if err := w.deps.Effects.EnqueueInboundSync(ctx, tx, nodeID); err != nil {
					return fmt.Errorf("enqueue cascade sync: %w", err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// UpdateFields changes only fields present in the request. Topology arrays are
// deliberately rejected here until the v4 reconciliation path can preserve
// direction identities and reissue material safely.
func (w *Writer) UpdateFields(ctx context.Context, id uuid.UUID, in input.Update) error {
	if w == nil || w.db == nil || id == uuid.Nil {
		return ErrInvalidWrite
	}
	if in.HopsSet || in.PositionsSet || in.DirectionsSet || len(in.Hops) > 0 || len(in.Positions) > 0 || len(in.Directions) > 0 {
		return fmt.Errorf("topology update requires reconciliation")
	}
	return pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var locked uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM cascades WHERE id=$1 FOR UPDATE`, id).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRow
		} else if err != nil {
			return fmt.Errorf("lock cascade: %w", err)
		}
		sets := make([]string, 0, 5)
		args := []any{id}
		add := func(column string, value any) {
			args = append(args, value)
			sets = append(sets, fmt.Sprintf("%s=$%d", column, len(args)))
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
			add("entry_policy_id", in.EntryPolicyID)
		}
		if len(sets) == 0 {
			return nil
		}
		sets = append(sets, "updated_at=CURRENT_TIMESTAMP")
		if _, err := tx.Exec(ctx, `UPDATE cascades SET `+strings.Join(sets, ",")+` WHERE id=$1`, args...); err != nil {
			return fmt.Errorf("update cascade: %w", err)
		}
		if w.deps.Effects == nil {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT node_id FROM cascade_hops WHERE cascade_id=$1 UNION SELECT node_id FROM cascade_position_nodes WHERE position_id IN (SELECT id FROM cascade_positions WHERE cascade_id=$1) UNION SELECT node_id FROM cascade_direction_nodes WHERE direction_id IN (SELECT id FROM cascade_directions WHERE cascade_id=$1)`, id)
		if err != nil {
			return fmt.Errorf("read cascade members: %w", err)
		}
		members := make([]uuid.UUID, 0, 8)
		for rows.Next() {
			var node uuid.UUID
			if err := rows.Scan(&node); err != nil {
				rows.Close()
				return err
			}
			members = append(members, node)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		sort.Slice(members, func(i, j int) bool { return members[i].String() < members[j].String() })
		for _, node := range members {
			if err := w.deps.Effects.EnqueueInboundSync(ctx, tx, node); err != nil {
				return fmt.Errorf("enqueue cascade sync: %w", err)
			}
		}
		return nil
	})
}
