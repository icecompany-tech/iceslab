// Package contract is what Topology gives the contexts above it (codex, rule 13): the
// stable part, it only grows (rule 21).
package contract

import (
	"context"

	"github.com/google/uuid"
)

// OutboundUse is one cascade direction standing on a named outbound.
type OutboundUse struct {
	CascadeID    uuid.UUID
	CascadeName  string
	DirectionTag int32
}

// Reader answers the questions about cascades the contexts above may ask.
type Reader struct{ store *store }

// OutboundUses says, per named outbound, which directions stand on it.
func (r *Reader) OutboundUses(ctx context.Context) (map[uuid.UUID][]OutboundUse, error) {
	return r.store.outboundUses(ctx)
}

// DirectionPools gives the current pool of nodes of each direction asked about. A
// direction on a named outbound has an empty pool.
func (r *Reader) DirectionPools(ctx context.Context, directionIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	return r.store.directionPools(ctx, directionIDs)
}
