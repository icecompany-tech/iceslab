package contract

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Saved is when a cascade was last saved and the nodes the save pushed to: the
// topology's in path order (positions, then the nodes behind the directions, each
// once), or the hops of a cascade from before the topology tables
// (cascade.service.ts:1648-1663).
type Saved struct {
	At    time.Time
	Nodes []uuid.UUID
}

// SavedCascade gives a cascade's save; false when there is none.
func (r *Reader) SavedCascade(ctx context.Context, id uuid.UUID) (Saved, bool, error) {
	at, found, err := r.store.cascadeSaved(ctx, id)
	if err != nil || !found {
		return Saved{}, found, err
	}
	rows, positions, err := r.store.cascadeMembers(ctx, id)
	if err != nil {
		return Saved{}, false, err
	}
	pick := func(kind string) []memberRow {
		var out []memberRow
		for _, m := range rows {
			if m.kind == kind {
				out = append(out, m)
			}
		}
		// The order within a position is the base's, as the old read had it.
		slices.SortStableFunc(out, func(a, b memberRow) int { return int(a.ord) - int(b.ord) })
		return out
	}
	out := Saved{At: at}
	var members []memberRow
	if positions > 0 {
		members = append(pick("position"), pick("direction")...)
	} else {
		members = pick("hop")
	}
	seen := make(map[uuid.UUID]struct{}, len(members))
	for _, m := range members {
		if positions > 0 {
			if _, ok := seen[m.node]; ok {
				continue
			}
			seen[m.node] = struct{}{}
		}
		out.Nodes = append(out.Nodes, m.node)
	}
	return out, true, nil
}

type memberRow struct {
	kind string
	ord  int32
	node uuid.UUID
}
