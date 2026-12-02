// Package squads is the Subscribers context's module of squads. In C1 it only reads
// squad settings and grants for the subscription snapshot.
package squads

import (
	"context"
	"fmt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/pgconv"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads/sqlcgen"
)

// Reader reads squads for the contexts above.
type Reader struct {
	q *sqlcgen.Queries
}

// NewReader reads through db, a pool or a transaction.
func NewReader(db sqlcgen.DBTX) *Reader {
	return &Reader{q: sqlcgen.New(db)}
}

// SnapshotSquads is every squad, ordered by id.
func (r *Reader) SnapshotSquads(ctx context.Context) ([]contract.SquadRecord, error) {
	rows, err := r.q.AllSquads(ctx)
	if err != nil {
		return nil, fmt.Errorf("squads: %w", err)
	}
	out := make([]contract.SquadRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, contract.SquadRecord{
			ID:                    pgconv.UUID(row.ID),
			Name:                  row.Name,
			HwidDeviceLimit:       pgconv.Int4(row.HwidDeviceLimit),
			RoutingPreset:         pgconv.Text(row.RoutingPreset),
			CustomRoutingPresetID: pgconv.UUIDPtr(row.CustomRoutingPresetID),
			HostGrant:             &contract.SquadHostGrant{ProfileIDs: row.ProfileIds, HostIDs: row.HostIds},
		})
	}
	return out, nil
}
