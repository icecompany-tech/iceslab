package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// MembershipCascadeEntries are the reached position-zero nodes whose cascade
// rules Fastify queues for a full push after syncing a subscriber (A-134).
func (r *Reader) MembershipCascadeEntries(ctx context.Context, nodes []uuid.UUID) ([]uuid.UUID, error) {
	rows, err := r.store.queries.MembershipCascadeEntries(ctx, nodes)
	if err != nil {
		return nil, fmt.Errorf("membership cascade entries: %w", err)
	}
	return rows, nil
}
