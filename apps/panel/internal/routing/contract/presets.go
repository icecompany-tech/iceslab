package contract

import (
	"context"

	"github.com/google/uuid"
)

// Presets answers about the operator's own routing presets.
type Presets struct{ store *presetStore }

// Names gives the name of each own preset asked about.
func (p *Presets) Names(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return p.store.names(ctx, ids)
}
