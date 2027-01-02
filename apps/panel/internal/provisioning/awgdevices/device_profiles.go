package awgdevices

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices/sqlcgen"
)

// DeviceProfiles returns the profile IDs managed per owner, including retained
// revocations. Pass the snapshot transaction and uuid.Nil to read all owners.
func DeviceProfiles(ctx context.Context, tx sqlcgen.DBTX, owner uuid.UUID) (map[string][]string, error) {
	if tx == nil {
		return nil, ErrInvalid
	}
	rows, err := sqlcgen.New(tx).ListAWGDeviceProfiles(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("read managed AWG device profiles: %w", err)
	}

	profiles := make(map[string][]string)
	for _, row := range rows {
		id := row.OwnerID.String()
		profiles[id] = append(profiles[id], row.ProfileID.String())
	}
	return profiles, nil
}
