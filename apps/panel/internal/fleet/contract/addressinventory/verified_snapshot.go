package addressinventory

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// VerifiedSnapshot reads the complete current observation for lease verification.
// The caller must check the selected address against its grant in the same transaction.
func (s *Store) VerifiedSnapshot(ctx context.Context, nodeID uuid.UUID, now time.Time) (wire.AddressSnapshot, error) {
	if nodeID == uuid.Nil || now.IsZero() {
		return wire.AddressSnapshot{}, ErrInventoryChanged
	}
	row, err := s.q.ReadAddressInventory(ctx, nodeID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wire.AddressSnapshot{}, errors.New("read current address inventory failed")
	}
	if err != nil || !row.Enabled || row.Unsupported || row.Failed || len(row.Snapshot) == 0 {
		return wire.AddressSnapshot{}, ErrInventoryChanged
	}
	snapshot, expected, baseline, err := decode(row.Snapshot, row.Expectations, row.Baseline)
	if err != nil || snapshot.Schema != 1 || snapshot.NodeID != nodeID.String() || snapshot.Routes == nil {
		return wire.AddressSnapshot{}, ErrInventoryChanged
	}
	generation, idErr := uuid.Parse(snapshot.Generation)
	revision, revErr := strconv.ParseUint(snapshot.Revision, 10, 64)
	observed, timeErr := time.Parse(time.RFC3339Nano, snapshot.ObservedAt)
	if idErr != nil || generation == uuid.Nil || generation.String() != snapshot.Generation ||
		revErr != nil || revision == 0 || strconv.FormatUint(revision, 10) != snapshot.Revision ||
		timeErr != nil || !fresh(observed, now) {
		return wire.AddressSnapshot{}, ErrInventoryChanged
	}

	// Never return a partial snapshot: removing a conflicting observation
	// would hide duplicate owners from the subsequent lease check.
	confirmed := false
	for _, a := range snapshot.Addresses {
		result := assess(a, expected[a.ID], baseline[a.ID], false)
		if result.State == "conflict" {
			return wire.AddressSnapshot{}, ErrInventoryChanged
		}
		if result.State == "confirmed" {
			if expected[a.ID] == "" && baseline[a.ID] == "" {
				return wire.AddressSnapshot{}, ErrInventoryChanged
			}
			confirmed = true
		}
	}
	if !confirmed {
		return wire.AddressSnapshot{}, ErrInventoryChanged
	}
	return snapshot, nil
}
