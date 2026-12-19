package contract

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// NodeSync is what the push wrote on a node: its last acknowledged push, why the
// last one failed, and the revisions asked for and applied.
type NodeSync struct {
	LastInboundSyncAt *time.Time
	LastError         []byte
	Desired, Applied  int64
	ConfigChangedAt   *time.Time
}

// Pushes answers about the pushes to nodes.
type Pushes struct{ store *store }

// Of gives each asked node's push state.
func (p *Pushes) Of(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]NodeSync, error) {
	return p.store.syncOf(ctx, nodes)
}
