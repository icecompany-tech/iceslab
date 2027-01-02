package contract

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// EntryDrawings reads a replacement ACL for the whole node entry.
type EntryDrawings struct {
	db     sqlcgen.DBTX
	pushes *Pushes
}

// Of returns a candidate for agent verification. Nil means the node needs
// preparation. Its panel sync markers cannot prove what the agent actually
// applied; that is checked against the candidate's mode and base digest.
func (d *EntryDrawings) Of(ctx context.Context, node uuid.UUID, asOf time.Time) (*wire.EntryDrawing, error) {
	all, err := d.pushes.Of(ctx, []uuid.UUID{node})
	if err != nil {
		return nil, fmt.Errorf("entry preparation: %w", err)
	}
	sync, found := all[node]
	if !found || !entryPushReady(sync) {
		return nil, nil
	}
	drawing, err := rendererFor(d.db, &asOf).EntryDrawing(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("entry drawing: %w", err)
	}
	return drawing, nil
}

func entryPushReady(sync NodeSync) bool {
	lastErr := bytes.TrimSpace(sync.LastError)
	return sync.LastInboundSyncAt != nil &&
		(len(lastErr) == 0 || bytes.Equal(lastErr, []byte("null"))) &&
		sync.Desired == sync.Applied &&
		(sync.ConfigChangedAt == nil || !sync.ConfigChangedAt.After(*sync.LastInboundSyncAt))
}
