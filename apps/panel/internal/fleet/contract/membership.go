package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// MembershipNode participates in incremental user sync even while unreachable.
type MembershipNode struct {
	ID         uuid.UUID
	Configured bool
}

func (n *Nodes) MembershipNodes(ctx context.Context, id *uuid.UUID) ([]MembershipNode, error) {
	rows, err := n.store.queries.MembershipNodes(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("membership nodes: %w", err)
	}
	result := make([]MembershipNode, 0, len(rows))
	for _, row := range rows {
		result = append(result, MembershipNode{row.ID, row.Configured})
	}
	return result, nil
}

func (n *Nodes) MembershipNodeIDs(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := n.MembershipNodes(ctx, nil)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids, nil
}
