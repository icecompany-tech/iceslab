package cascades

import (
	"context"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AllocateDirectionTags returns fresh monotonic tags. Existing tags are never
// reused, which keeps already-issued client UUIDs bound to their old direction.
func AllocateDirectionTags(next int, existing map[int]struct{}, count int) ([]int, int, error) {
	if next < 1 {
		next = 1
	}
	if count < 0 {
		return nil, next, fmt.Errorf("negative direction count")
	}
	used := make(map[int]struct{}, len(existing)+count)
	for tag := range existing {
		used[tag] = struct{}{}
	}
	out := make([]int, 0, count)
	for len(out) < count {
		if next > 255 {
			return nil, next, fmt.Errorf("direction tag range exhausted")
		}
		if _, ok := used[next]; ok {
			next++
			continue
		}
		out = append(out, next)
		used[next] = struct{}{}
		next++
	}
	return out, next, nil
}

// BasicGates performs database-local topology invariants. Fleet/Core/Policy
// admission remains a separate gate and can be composed by the application.
type BasicGates struct{}

func (BasicGates) Validate(ctx context.Context, tx pgx.Tx, req TopologyMaterialRequest) error {
	nodes := make(map[uuid.UUID]struct{})
	positions := make(map[int]struct{})
	for _, h := range req.Hops {
		if h.NodeID == uuid.Nil {
			return fmt.Errorf("hop has empty node id")
		}
		if _, ok := nodes[h.NodeID]; ok {
			return fmt.Errorf("duplicate node %s", h.NodeID)
		}
		nodes[h.NodeID] = struct{}{}
	}
	for _, p := range req.Positions {
		if _, ok := positions[p.Position]; ok {
			return fmt.Errorf("duplicate position %d", p.Position)
		}
		positions[p.Position] = struct{}{}
		if p.Position < 0 {
			return fmt.Errorf("negative position %d", p.Position)
		}
		for _, id := range p.NodeIDs {
			if id == uuid.Nil {
				return fmt.Errorf("position has empty node id")
			}
			nodes[id] = struct{}{}
		}
	}
	if len(req.Positions) > 0 {
		ordered := make([]int, 0, len(positions))
		for p := range positions {
			ordered = append(ordered, p)
		}
		sort.Ints(ordered)
		for i, p := range ordered {
			if p != i {
				return fmt.Errorf("positions must start at zero and be contiguous")
			}
		}
	}
	for _, d := range req.Directions {
		for _, id := range d.NodeIDs {
			if id == uuid.Nil {
				return fmt.Errorf("direction has empty node id")
			}
			nodes[id] = struct{}{}
		}
	}
	if len(nodes) == 0 {
		return fmt.Errorf("topology has no nodes")
	}
	ids := make([]uuid.UUID, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	var found int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE id = ANY($1::uuid[]) AND deleted_at IS NULL`, ids).Scan(&found); err != nil {
		return fmt.Errorf("check cascade nodes: %w", err)
	}
	if found != len(ids) {
		return fmt.Errorf("cascade references missing or deleted node")
	}
	return nil
}
