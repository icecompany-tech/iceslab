// Package contract is what Delivery gives the contexts above it (codex, rule 13): the
// stable part, it only grows (rule 21).
package contract

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// RequestRetentionDays is how far back the subscription request history goes
// (retention.cron.ts:21): beyond it a quiet subscriber has no request on record.
const RequestRetentionDays = 90

// Fetch says, for one subscriber, whether they fetched the subscription after a
// moment and whether any fetch of theirs is on record.
type Fetch struct {
	After, Ever bool
}

// Fetches reads the subscription request history.
type Fetches struct{ store *store }

// Of gives the fetches of each user asked about, "after" strictly later than at.
func (f *Fetches) Of(ctx context.Context, users []uuid.UUID, at time.Time) (map[uuid.UUID]Fetch, error) {
	return f.store.fetches(ctx, users, at)
}
