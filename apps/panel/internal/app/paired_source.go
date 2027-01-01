package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

const maxPairExtension = math.MaxInt64 / int64(time.Second)

func parsePairChange(action string, fields map[string]json.RawMessage) *exitrights.PairChange {
	c := &exitrights.PairChange{Action: action}
	if json.Unmarshal(fields["expectedLeaseVersion"], &c.LeaseVersion) != nil || c.LeaseVersion <= 0 || c.LeaseVersion == math.MaxInt64 ||
		json.Unmarshal(fields["expectedAWGLeaseVersion"], &c.AWGVersion) != nil || c.AWGVersion <= 0 || c.AWGVersion == math.MaxInt64 {
		return nil
	}
	if action == "renewPausedPair" {
		var seconds int64
		if len(fields) != 5 || json.Unmarshal(fields["extendSeconds"], &seconds) != nil || seconds < 1 || seconds > maxPairExtension {
			return nil
		}
		c.Extension = time.Duration(seconds) * time.Second
	} else if len(fields) != 4 {
		return nil
	}
	return c
}

func pairChangeFields(obj *huma.Schema, action string) {
	for _, name := range []string{"expectedLeaseVersion", "expectedAWGLeaseVersion"} {
		obj.Properties[name] = &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0)}
		obj.Required = append(obj.Required, name)
	}
	if action == "renewPausedPair" {
		obj.Properties["extendSeconds"] = &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0), Maximum: new(float64(maxPairExtension))}
		obj.Required = append(obj.Required, "extendSeconds")
	}
}

func changePairedSource(ctx context.Context, tx pgx.Tx, a productaccess.Assignment, c exitrights.PairChange) (int64, error) {
	if a.Denied || a.LeaseID == uuid.Nil || productaccess.IsSharedTicket(a.LeaseID) || a.LeaseVersion != c.LeaseVersion || !a.ExpiresAt.IsZero() {
		return 0, productaccess.ErrConflict
	}
	if c.Action == "resumePair" {
		// Both confirmed and pending deliveries can still be active at the
		// node. The worker drops the receipt only after withdrawal succeeds.
		receipts, err := productaccess.ListPersonalReceipts(ctx, tx)
		if err != nil {
			return 0, fmt.Errorf("list personal receipts: %w", err)
		}
		for _, r := range receipts {
			if r.AssignmentID == a.ID || r.LeaseID == a.LeaseID {
				return 0, productaccess.ErrConflict
			}
		}
	}
	c.UserID, c.ProductID, c.LeaseID = a.UserID, a.ProductID, a.LeaseID
	next, err := exitrights.ChangePairInTx(ctx, tx, c)
	if err != nil {
		return 0, dedicatedFailure(err)
	}
	if c.Action == "resumePair" {
		clear, err := nativegre.AWGLeaseRetired(ctx, tx, next.ExitNodeID, next.AWGLeaseID)
		if err != nil {
			return 0, fmt.Errorf("check retired AWG lease: %w", err)
		}
		if !clear {
			return 0, productaccess.ErrConflict
		}
	}
	return next.LeaseVersion, nil
}
