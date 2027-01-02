// Package contract is what Metering gives the contexts above it (codex, rule 13):
// the stable part, it only grows (rule 21).
package contract

import (
	"context"

	"github.com/google/uuid"
)

// UsageDay is one node's traffic for one user on one day, as the stats poller folds
// it. A day with no traffic has no row.
type UsageDay struct {
	Day      string // YYYY-MM-DD
	NodeID   uuid.UUID
	BytesIn  int64
	BytesOut int64
}

// Usage answers the questions about a user's traffic history.
type Usage struct{ store *store }

// Days gives a user's rows between two days, both included, by day; rows of one day
// in the order the base gives them.
func (u *Usage) Days(ctx context.Context, user uuid.UUID, start, end string) ([]UsageDay, error) {
	return u.store.days(ctx, user, start, end)
}
