package snapshot

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/pgconv"
)

// Only the existence of the allocation affects the read-only link list.
type AWGPeer struct {
	UserID    string `json:"userId"`
	ProfileID string `json:"profileId"`
}

func ReadAWGPeers(ctx context.Context, db sqlcgen.DBTX, hosts []DirectHost) ([]AWGPeer, error) {
	seen := map[string]bool{}
	var profiles []pgtype.UUID
	for _, host := range hosts {
		if host.Extra == nil || host.Extra.Kind != "amneziawg" || seen[host.ProfileID] {
			continue
		}
		var id pgtype.UUID
		if err := id.Scan(host.ProfileID); err != nil {
			return nil, fmt.Errorf("invalid AWG profile ID: %w", err)
		}
		profiles = append(profiles, id)
		seen[host.ProfileID] = true
	}
	if len(profiles) == 0 {
		return nil, nil
	}
	rows, err := sqlcgen.New(db).SubscriptionAWGPeers(ctx, profiles)
	if err != nil {
		return nil, err
	}
	result := make([]AWGPeer, 0, len(rows))
	for _, row := range rows {
		result = append(result, AWGPeer{UserID: pgconv.UUID(row.UserID), ProfileID: pgconv.UUID(row.ProfileID)})
	}
	return result, nil
}
