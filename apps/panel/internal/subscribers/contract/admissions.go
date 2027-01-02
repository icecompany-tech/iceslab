package contract

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

// NodeAdmission is the desired scope of one active user on the requested
// node. InboundIDs are binding IDs. An explicit empty array removes that user
// everywhere on the node; omitting the field would grant legacy broad access.
type NodeAdmission struct {
	UserID     uuid.UUID   `json:"userId"`
	InboundIDs []uuid.UUID `json:"inboundIds"`
}

func (g *Gates) nodeAdmissions(ctx context.Context, node uuid.UUID, at time.Time) ([]NodeAdmission, error) {
	// A LEFT JOIN retains users that lost their last membership. No subscriber
	// credentials or tokens are selected in this comparison.
	rows, err := g.store.queries.NodeRosterMemberships(ctx, at.Truncate(time.Millisecond))
	if err != nil {
		return nil, fmt.Errorf("roster memberships: %w", err)
	}
	groups := make([]uuid.UUID, 0)
	seen := make(map[uuid.UUID]bool)
	for _, row := range rows {
		if row.GroupID != nil && !seen[*row.GroupID] {
			seen[*row.GroupID] = true
			groups = append(groups, *row.GroupID)
		}
	}
	reached, err := g.reachedAt(ctx, groups, node)
	if err != nil {
		return nil, err
	}
	roster := make([]NodeAdmission, 0)
	for i := 0; i < len(rows); {
		id := rows[i].UserID
		var memberships []uuid.UUID
		for i < len(rows) && rows[i].UserID == id {
			if group := rows[i].GroupID; group != nil {
				memberships = append(memberships, *group)
			}
			i++
		}
		bindings := make([]uuid.UUID, 0)
		for _, grants := range reached.forUser(id, memberships, at) {
			for _, b := range grants {
				bindings = append(bindings, b.ID)
			}
		}
		// reachOfUsers unions all speaking squads and sorts canonical UUIDs.
		slices.SortFunc(bindings, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
		roster = append(roster, NodeAdmission{UserID: id, InboundIDs: slices.Compact(bindings)})
	}
	return roster, nil
}
