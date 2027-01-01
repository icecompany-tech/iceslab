package exitrights

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights/sqlcgen"
)

// RegionalExitEvidence is internal to the planning transaction. Neither
// addresses nor inventory bodies are operator request parameters.
type RegionalExitEvidence struct {
	ClaimBeforeRemoval bool
	Stamp, NAT         [32]byte
	Until              time.Time
}

// CheckRegionalExit uses the same node and public-IP claims as dedicated
// reservations. A removed, offline node need not prove continued service.
func CheckRegionalExit(ctx context.Context, tx pgx.Tx, id, region, direction uuid.UUID, removed bool) (RegionalExitEvidence, bool, error) {
	var e RegionalExitEvidence
	inv, found, err := addressinventory.ReadLocked(ctx, tx, id)
	if err != nil || !found {
		return e, false, err
	}
	c, err := dedicatedConflicts(ctx, tx, id, inv)
	if err != nil {
		return e, false, err
	}
	if c.DedicatedLeases != 0 {
		if !removed {
			return e, false, nil
		}
		detachable, err := sqlcgen.New(tx).CanDetachRegionalConflict(ctx, sqlcgen.CanDetachRegionalConflictParams{NodeID: id, DirectionID: direction, RegionID: region})
		if err != nil || !detachable {
			return e, false, err
		}
	}
	if c.OtherLeases != 0 || c.SharedAddresses != 0 || c.NativeLinks != 0 || c.OrdinaryBindings != 0 {
		return e, false, nil
	}
	if removed {
		pinned, err := sqlcgen.New(tx).HasRegionalExitClaim(ctx, sqlcgen.HasRegionalExitClaimParams{NodeID: id, DirectionID: direction, RegionID: region})
		if err != nil {
			return e, false, err
		}
		e.ClaimBeforeRemoval = !pinned
	}
	if !removed || e.ClaimBeforeRemoval {
		a, err := selectDedicatedAddress(inv, "", "")
		if err != nil {
			return e, false, nil
		}
		for _, candidate := range inv.Addresses {
			if candidate.State == "conflict" || (candidate.Kind == "host" && candidate.Up && candidate.ID != a.ID) {
				return e, false, nil
			}
		}
		at, err := time.Parse(time.RFC3339Nano, inv.ObservedAt)
		if err != nil {
			return e, false, nil
		}
		e.Until = at.Add(addressinventory.MaxAge)
		taken, err := sqlcgen.New(tx).OtherRegionalClaim(ctx, sqlcgen.OtherRegionalClaimParams{NodeID: id, RegionID: region, DirectionID: direction, PublicIp: a.PublicIP})
		if err != nil || taken {
			return e, false, err
		}
		e.NAT = sha256.Sum256([]byte(a.PublicIP))
	}
	data, err := json.Marshal([]any{inv, inv.Generation, inv.Revision, inv.ExpectationVersion, c})
	if err != nil {
		return e, false, err
	}
	e.Stamp = sha256.Sum256(data)
	return e, true, nil
}

// ManagedRegionalDirections protects stable tags in the ordinary editor.
func ManagedRegionalDirections(ctx context.Context, tx pgx.Tx, cascade uuid.UUID) ([]uuid.UUID, error) {
	return sqlcgen.New(tx).ManagedRegionalDirections(ctx, cascade)
}

// BlockedRegionalCascades is read in the same snapshot as subscription
// hosts. It grants no rights and does not acknowledge node withdrawal.
func BlockedRegionalCascades(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	return sqlcgen.New(tx).BlockedRegionalCascades(ctx)
}

// ClaimRegionalExit runs while the member belongs to the direction.
// Fence writers racing the earlier snapshot, including first removal.
func ClaimRegionalExit(ctx context.Context, tx pgx.Tx, id, region, direction uuid.UUID) error {
	if tx == nil || id == uuid.Nil || region == uuid.Nil || direction == uuid.Nil {
		return ErrInvalidRequest
	}
	inv, found, err := addressinventory.ReadLocked(ctx, tx, id)
	if err != nil {
		return err
	}
	if !found {
		return ErrUnconfirmed
	}
	a, err := selectDedicatedAddress(inv, "", "")
	if err != nil {
		return err
	}
	n, err := sqlcgen.New(tx).ClaimRegionalExit(ctx, sqlcgen.ClaimRegionalExitParams{NodeID: id, RegionID: region, DirectionID: direction, PublicIp: a.PublicIP})
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrLeaseConflict
	}
	return nil
}
