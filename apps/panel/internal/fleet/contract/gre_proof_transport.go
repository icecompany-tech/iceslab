package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// GRECascadeCapabilities returns the agents' explicit GRE health capability.
func (t *UserTransport) GRECascadeCapabilities(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]CascadeCapability, error) {
	facts, err := t.nodes.CascadeCapabilities(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read GRE agent capabilities: %w", err)
	}
	return facts, nil
}
