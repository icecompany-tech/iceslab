package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// GRECascadeCapabilities checks the current agents over mTLS. Stored health
// remains useful for operator selection but can survive an agent downgrade.
func (t *UserTransport) GRECascadeCapabilities(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]CascadeCapability, error) {
	facts := make(map[uuid.UUID]CascadeCapability, len(ids))
	for _, id := range ids {
		health, err := t.PollHealth(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("poll GRE agent capabilities: %w", err)
		}
		inventory, err := health.inventory()
		if err != nil {
			return nil, fmt.Errorf("encode GRE agent capabilities: %w", err)
		}
		facts[id] = ParseCascadeCapability(inventory)
	}
	return facts, nil
}
