package app

import (
	"context"
	"fmt"
	"slices"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/jackc/pgx/v5"
)

// Remove the whole entry before variants and peers are built. Clearing the
// cascade marker would turn the entry into a direct route.
func filterRegionalHosts(ctx context.Context, tx pgx.Tx, hosts []snapshot.DirectHost) ([]snapshot.DirectHost, error) {
	if !slices.ContainsFunc(hosts, func(h snapshot.DirectHost) bool {
		return h.CascadeID != "" || h.ChainGate != "" || (h.Extra != nil && h.Extra.EntryCascadeID != "")
	}) {
		return hosts, nil
	}
	ids, err := exitrights.BlockedRegionalCascades(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read blocked regional cascades: %w", err)
	}
	if len(ids) == 0 {
		return hosts, nil
	}
	blocked := make(map[string]bool, len(ids))
	for _, id := range ids {
		blocked[id.String()] = true
	}
	return slices.DeleteFunc(hosts, func(h snapshot.DirectHost) bool {
		return blocked[h.CascadeID] || blocked[h.ChainGate] || (h.Extra != nil && blocked[h.Extra.EntryCascadeID])
	}), nil
}
