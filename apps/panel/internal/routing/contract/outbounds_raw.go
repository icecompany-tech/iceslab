package contract

import (
	"context"

	"github.com/google/uuid"
)

// RawOutbound is a named outbound as stored, its config whole: what the chain of
// the node that dials it is drawn from. Never an answer of the API.
type RawOutbound struct {
	Type   string
	Config []byte
}

// Outbounds reads the named outbounds for a render.
type Outbounds struct{ store *geoStore }

// ByID gives each asked outbound.
func (o *Outbounds) ByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]RawOutbound, error) {
	return o.store.outboundsByID(ctx, ids)
}
