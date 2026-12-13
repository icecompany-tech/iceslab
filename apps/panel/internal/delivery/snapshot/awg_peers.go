package snapshot

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/pgconv"
)

// Link lists require only existence. A prepared address is scoped to the user and an authorized profile.
type AWGPeer struct {
	UserID    string `json:"userId"`
	ProfileID string `json:"profileId"`
	IP        string `json:"ip,omitempty"`
}

func ReadAWGPeers(ctx context.Context, db sqlcgen.DBTX, hosts []DirectHost) ([]AWGPeer, error) {
	return readAWGPeers(ctx, db, hosts, pgtype.UUID{})
}
func readAWGPeers(ctx context.Context, db sqlcgen.DBTX, hosts []DirectHost, userID pgtype.UUID) ([]AWGPeer, error) {
	seen := map[string]bool{}
	var profiles, hostIDs, gateIDs []pgtype.UUID
	for _, host := range hosts {
		if host.Extra == nil || host.Extra.Kind != "amneziawg" {
			continue
		}
		if host.ID != "" {
			var hostID pgtype.UUID
			if err := hostID.Scan(host.ID); err != nil {
				return nil, fmt.Errorf("invalid AWG host ID: %w", err)
			}
			var gateID pgtype.UUID // SQL NULL denotes a direct host.
			if host.ChainGate != "" {
				if err := gateID.Scan(host.ChainGate); err != nil {
					return nil, fmt.Errorf("invalid AWG chain gate: %w", err)
				}
			}
			hostIDs = append(hostIDs, hostID)
			gateIDs = append(gateIDs, gateID)
		}
		if seen[host.ProfileID] {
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
	rows, err := sqlcgen.New(db).SubscriptionAWGPeers(ctx, sqlcgen.SubscriptionAWGPeersParams{ProfileIds: profiles, HostIds: hostIDs, GateIds: gateIDs, SubscriberID: userID})
	if err != nil {
		return nil, fmt.Errorf("query subscription AWG peers: %w", err)
	}
	result := make([]AWGPeer, 0, len(rows))
	for _, row := range rows {
		peer := AWGPeer{UserID: pgconv.UUID(row.UserID), ProfileID: pgconv.UUID(row.ProfileID)}
		if ip, err := netip.ParseAddr(row.Ip); err == nil && ip.Is4() {
			peer.IP = ip.String()
		}
		result = append(result, peer)
	}
	return result, nil
}
