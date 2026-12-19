package contract

import (
	"context"

	"github.com/google/uuid"
)

// PolicyRuleLists are the match lists of one rule of a node policy.
type PolicyRuleLists struct {
	Domain, IP []string
}

// NodePolicyLists is a node policy with its rules' lists, every rule, the disabled
// ones too, and the nodes that run it, deleted ones too: whether a node is deleted is
// Fleet's to say.
type NodePolicyLists struct {
	ID    uuid.UUID
	Name  string
	Rules []PolicyRuleLists
	Nodes []uuid.UUID
}

// NodePolicyLists gives every node policy in the base's order.
func (r *Reader) NodePolicyLists(ctx context.Context) ([]NodePolicyLists, error) {
	return r.store.nodePolicyLists(ctx)
}

// CascadeEnds are the nodes at the ends of enabled cascades: the entries (position 0
// of the topology tables and hop 0 of a cascade from before them) and the nodes
// behind a direction. Deleted nodes are not left out here.
func (r *Reader) CascadeEnds(ctx context.Context) (entries, exits []uuid.UUID, err error) {
	members, err := r.store.enabledMembers(ctx)
	if err != nil {
		return nil, nil, err
	}
	seenIn, seenOut := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, m := range members {
		switch {
		case m.Kind == "direction" && !seenOut[m.NodeID]:
			seenOut[m.NodeID] = true
			exits = append(exits, m.NodeID)
		case m.Kind != "direction" && m.Position == 0 && !seenIn[m.NodeID]:
			seenIn[m.NodeID] = true
			entries = append(entries, m.NodeID)
		}
	}
	return entries, exits, nil
}
