package contract

import (
	"context"

	"github.com/google/uuid"
)

// HidingCascade is the cascade that keeps a node out of every subscription.
type HidingCascade struct {
	CascadeID   uuid.UUID
	CascadeName string
}

// Member is one node of an enabled cascade: a hop or a position by its number, or a
// direction (Position -1).
type Member struct {
	CascadeID       uuid.UUID
	CascadeName     string
	HideHopsFromSub bool
	NodeID          uuid.UUID
	Position        int32
	Kind            string
}

// HiddenNodes gives the nodes a cascade hides: a transit or an exit of an enabled,
// living cascade that hides its hops, unless the node is an entry of one. Where two
// hide it, the first by name is named (cascade.service.ts:934-985).
func (r *Reader) HiddenNodes(ctx context.Context) (map[uuid.UUID]HidingCascade, error) {
	members, err := r.store.enabledMembers(ctx)
	if err != nil {
		return nil, err
	}
	return hiddenOf(members), nil
}

// hiddenOf is the rule, on members in the ownership order.
func hiddenOf(members []Member) map[uuid.UUID]HidingCascade {
	dead := deadOf(members)
	entry := map[uuid.UUID]bool{}
	hidden := map[uuid.UUID]HidingCascade{}
	for _, m := range members {
		if dead[m.CascadeID] || !m.HideHopsFromSub {
			continue
		}
		if m.Kind != "direction" && m.Position == 0 {
			entry[m.NodeID] = true
			continue
		}
		seen, ok := hidden[m.NodeID]
		if !ok || m.CascadeName < seen.CascadeName {
			hidden[m.NodeID] = HidingCascade{CascadeID: m.CascadeID, CascadeName: m.CascadeName}
		}
	}
	for id := range entry {
		delete(hidden, id)
	}
	return hidden
}

// deadOf is A-223: an enabled cascade is dead whole when an older enabled one holds
// any of its nodes. Members come oldest cascade first.
func deadOf(members []Member) map[uuid.UUID]bool {
	owner := map[uuid.UUID]uuid.UUID{}
	dead := map[uuid.UUID]bool{}
	for _, m := range members {
		held, ok := owner[m.NodeID]
		if !ok {
			owner[m.NodeID] = m.CascadeID
			continue
		}
		if held != m.CascadeID {
			dead[m.CascadeID] = true
		}
	}
	return dead
}
