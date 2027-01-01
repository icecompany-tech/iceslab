package contract

import (
	"context"

	"github.com/google/uuid"
)

func (t *UserTransport) leaseTarget(ctx context.Context, nodeID uuid.UUID) (*inboundAgentTarget, error) {
	target := t.pinned
	if target == nil {
		var err error
		target, err = t.nodes.transportTarget(ctx, nodeID, nil)
		if err != nil {
			return nil, err
		}
	}
	if target.node != nodeID {
		return nil, ErrAgentUnavailable
	}
	return target, nil
}

// LeaseTargetCheck rechecks the endpoint and trust material in the final
// database snapshot. The mTLS exchange never holds a database connection.
type LeaseTargetCheck func(context.Context, *Nodes) error
