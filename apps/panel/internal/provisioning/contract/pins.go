// Package contract is what Provisioning gives the contexts above it (codex, rule 13):
// the stable part, it only grows (rule 21).
package contract

import (
	"context"

	"github.com/google/uuid"
)

// Pin is the version of a geo set a node stands on; what the version holds is
// Routing's to say.
type Pin struct {
	VersionID uuid.UUID
}

// Pins answers where the nodes stand.
type Pins struct{ store *store }

// GeoPins gives, of the nodes asked, those pinned to a version of the set.
func (p *Pins) GeoPins(ctx context.Context, set uuid.UUID, nodes []uuid.UUID) (map[uuid.UUID]Pin, error) {
	return p.store.geoPins(ctx, set, nodes)
}
