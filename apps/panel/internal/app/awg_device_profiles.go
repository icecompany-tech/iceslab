package app

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

// Read the owner/profile relation in the same transaction as the catalog.
// This marker only suppresses an absent legacy endpoint. It cannot confirm a
// peer or authorize an AWG download. Neither devices nor their keys cross to sub.
func projectDeviceProfiles(ctx context.Context, tx pgx.Tx, data *snapshot.Snapshot, owner uuid.UUID) error {
	profiles := make(map[string]bool)
	for _, host := range data.DirectHosts {
		if host.Extra != nil && (host.Extra.Kind == "amneziawg" || host.Extra.Kind == "awg-pending") {
			profiles[host.ProfileID] = true
		}
	}
	if len(profiles) == 0 {
		return nil
	}
	devices, err := awgdevices.DeviceProfiles(ctx, tx, owner)
	if err != nil {
		return fmt.Errorf("read AWG device profiles: %w", err)
	}
	if len(devices) == 0 {
		return nil
	}
	type relation struct{ user, profile string }
	legacy := make(map[relation]bool, len(data.AWGPeers))
	for _, peer := range data.AWGPeers {
		legacy[relation{peer.UserID, peer.ProfileID}] = true
	}
	data.DeviceOnlyAWG = make(map[string][]string)
	for _, user := range data.Users {
		for _, profile := range devices[user.ID] {
			if profiles[profile] && !legacy[relation{user.ID, profile}] {
				data.DeviceOnlyAWG[user.ID] = append(data.DeviceOnlyAWG[user.ID], profile)
			}
		}
	}
	return nil
}
