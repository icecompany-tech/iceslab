package contract

import (
	"context"

	"github.com/google/uuid"
)

// NodeState is a node's name, status and the chain it reported, deleted or not.
type NodeState struct {
	Name, Status string
	ChainStatus  []byte
}

// States gives each asked node's state.
func (n *Nodes) States(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]NodeState, error) {
	return n.store.states(ctx, ids)
}
