package cascades

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

type DirectionPlan struct {
	ID    uuid.UUID
	Tag   int
	Input input.Direction
}

// ReconcileDirections preserves IDs/tags for explicitly identified existing
// directions and allocates monotonic tags for new directions. It never silently
// reuses a tag or accepts the same direction ID twice.
func ReconcileDirections(existing []StoredDirection, requested []input.Direction, next int) ([]DirectionPlan, int, error) {
	byID := make(map[uuid.UUID]StoredDirection, len(existing))
	used := make(map[int]struct{}, len(existing))
	for _, d := range existing {
		if d.ID == uuid.Nil || d.Tag < 1 || d.Tag > input.MaxDirectionTag {
			return nil, next, fmt.Errorf("invalid stored direction identity")
		}
		// Include removed rows: the old client tag must stay retired even
		// if a legacy cursor trails the greatest tag in the locked snapshot.
		next = max(next, int(d.Tag)+1)
		byID[d.ID] = d
		used[int(d.Tag)] = struct{}{}
	}
	plans := make([]DirectionPlan, 0, len(requested))
	newIndexes := make([]int, 0)
	seen := make(map[uuid.UUID]struct{}, len(requested))
	for i, d := range requested {
		if d.ID == nil {
			newIndexes = append(newIndexes, i)
			continue
		}
		if _, duplicate := seen[*d.ID]; duplicate {
			return nil, next, fmt.Errorf("direction %s appears more than once", *d.ID)
		}
		seen[*d.ID] = struct{}{}
		old, ok := byID[*d.ID]
		if !ok {
			return nil, next, fmt.Errorf("direction %s is not part of cascade", *d.ID)
		}
		plans = append(plans, DirectionPlan{ID: old.ID, Tag: int(old.Tag), Input: d})
	}
	tags, next, err := AllocateDirectionTags(next, used, len(newIndexes))
	if err != nil {
		return nil, next, err
	}
	for i, index := range newIndexes {
		plans = append(plans, DirectionPlan{ID: uuid.New(), Tag: tags[i], Input: requested[index]})
	}
	// Restore request order after matching existing and new directions.
	ordered := make([]DirectionPlan, len(requested))
	newAt := 0
	for i, d := range requested {
		if d.ID == nil {
			ordered[i] = plans[len(plans)-len(newIndexes)+newAt]
			newAt++
			continue
		}
		for _, p := range plans {
			if p.Input.ID != nil && *p.Input.ID == *d.ID {
				ordered[i] = p
				break
			}
		}
	}
	return ordered, next, nil
}
