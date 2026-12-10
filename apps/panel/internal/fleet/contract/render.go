package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// RenderFacts are what a push reads off the node row: its address and self-steal
// domain, its resolver, and the material the panel minted for it, as stored.
type RenderFacts struct {
	Address      string
	Domain       *string
	Status       string
	Deleted      bool
	DNS          []byte
	HysteriaTLS  []byte
	Awg3Geometry []byte
	WarpEnabled  bool
	WarpAccount  []byte
}

// RenderFacts gives a node's render facts; false when there is no such row.
func (n *Nodes) RenderFacts(ctx context.Context, id uuid.UUID) (RenderFacts, bool, error) {
	return n.store.renderFacts(ctx, id)
}

// LiveAddresses gives the address of each asked node that is not deleted.
func (n *Nodes) LiveAddresses(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return n.store.liveAddresses(ctx, ids)
}

// Addresses gives the address of each asked node, deleted or not: the hops of a
// cascade from before the topology tables are dialled by it as stored
// (cascade.service.ts:3165-3188).
func (n *Nodes) Addresses(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := n.store.queries.Addresses(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("addresses: %w", err)
	}
	out := make(map[uuid.UUID]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Address
	}
	return out, nil
}

// PolicyDrawn is the agent's last report of what its xray did with the node policy
// (nodes.policy_drawn, A-232), as stored; nil when it has not reported.
func (n *Nodes) PolicyDrawn(ctx context.Context, id uuid.UUID) ([]byte, error) {
	rows, err := n.store.queries.PolicyDrawn(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("policy drawn: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}
