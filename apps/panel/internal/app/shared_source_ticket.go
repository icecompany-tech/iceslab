package app

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// Called under the product writer lock in a serializable transaction. The
// tentative write is subsequently checked through the same resolver as delivery.
func prepareSharedTicket(ctx context.Context, tx pgx.Tx, a productaccess.Assignment, change *personalChange, now time.Time) (uuid.UUID, error) {
	b, err := sharedDirect(ctx, tx, a.ProductID)
	if err != nil {
		return uuid.Nil, productaccess.ErrConflict
	}
	snapshot, err := addressinventory.New(tx).VerifiedSnapshot(ctx, b.NodeID, now)
	if err != nil {
		return uuid.Nil, productaccess.ErrConflict
	}
	proof, err := exitrights.SharedSourceProof(ctx, tx, a.ProductID, a.UserID, b.NodeID, snapshot, now)
	if err != nil || proof.Revision != change.poolRevision || proof.Source.AddressID != change.sharedAddress {
		return uuid.Nil, productaccess.ErrConflict
	}
	return membership.SharedTicket(a, b.BindingID, b.NodeID, proof, proof.Revision), nil
}

// An ACK in flight can outlive revocation. Free a slot only after the worker
// has also dropped its durable obligation to remove the previous source.
func sharedTicketRelease(ctx context.Context, tx pgx.Tx, policy *productaccess.Policy, product, user uuid.UUID) (bool, error) {
	revoked := false
	for _, a := range policy.Assignments {
		if a.ProductID != product || a.UserID != user || !productaccess.IsSharedTicket(a.LeaseID) {
			continue
		}
		if !a.Revoked {
			return false, exitrights.ErrNoAccess
		}
		revoked = true
	}
	if !revoked {
		return false, nil
	}
	receipts, err := productaccess.ListPersonalReceipts(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("check withdrawal receipts: %w", err)
	}
	for _, r := range receipts {
		if r.UserID == user && productaccess.IsSharedTicket(r.LeaseID) {
			for _, a := range policy.Assignments {
				if a.Revoked && a.ProductID == product && a.ID == r.AssignmentID {
					return false, exitrights.ErrConflict
				}
			}
		}
	}
	return true, nil
}
