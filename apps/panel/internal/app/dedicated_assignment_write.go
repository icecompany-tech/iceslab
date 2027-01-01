package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

func dedicatedFailure(err error) error {
	for _, conflict := range []error{exitrights.ErrLeaseConflict, exitrights.ErrLeaseState, exitrights.ErrConflict, exitrights.ErrLeaseStale, exitrights.ErrNoAccess, exitrights.ErrUnavailable, exitrights.ErrUnconfirmed, exitrights.ErrExpired, subscribers.ErrPersonalSourceDenied} {
		if errors.Is(err, conflict) {
			return productaccess.ErrConflict
		}
	}
	return err
}

func dedicatedOwner(a productaccess.Assignment) exitrights.DedicatedOwner {
	return exitrights.DedicatedOwner{Assignment: a.ID, Product: a.ProductID, User: a.UserID}
}

func dedicatedUserAssignment(policy *productaccess.Policy, id uuid.UUID) (productaccess.Assignment, error) {
	for _, a := range policy.Assignments {
		if a.ID != id {
			continue
		}
		if a.UserID == uuid.Nil || a.SquadID != uuid.Nil {
			return productaccess.Assignment{}, productaccess.ErrConflict
		}
		return a, nil
	}
	return productaccess.Assignment{}, productaccess.ErrNotFound
}

// A reservation narrows an existing direct grant immediately. Resolving
// its permissions is not a route ACK: a pending lease cannot publish a
// personal source and must not leave an ordinary fallback in the roster.
func writeDedicatedChange(ctx context.Context, tx pgx.Tx, before *productaccess.Policy, change productAccessChange, store *exitrights.Store) (int64, uuid.UUID, exitrights.Lease, error) {
	var lease exitrights.Lease
	a, err := dedicatedUserAssignment(before, change.id)
	if err != nil {
		return 0, uuid.Nil, lease, err
	}
	if a.Version != change.expected || a.Revoked {
		return 0, uuid.Nil, lease, productaccess.ErrConflict
	}
	locked, err := subscribers.TryMembershipWrite(ctx, tx, a.UserID)
	if err != nil {
		return 0, uuid.Nil, lease, fmt.Errorf("lock dedicated membership: %w", err)
	}
	if !locked {
		return 0, uuid.Nil, lease, productaccess.ErrConflict
	}
	c := change.dedicated
	if c.revoke {
		if a.LeaseID == uuid.Nil || a.LeaseVersion <= 0 || c.leaseVersion < a.LeaseVersion || productaccess.IsSharedTicket(a.LeaseID) {
			return 0, uuid.Nil, lease, productaccess.ErrConflict
		}
		// Compare both operator-supplied revisions. Expiry can change the
		// lease independently, so the assignment's old reference alone
		// cannot authorize a withdrawal. The store locks and checks the
		// exact lease, operation, product, owner and observed version.
		withdrawn, err := exitrights.WithdrawDedicatedInTx(ctx, tx, dedicatedOwner(a), a.LeaseID, c.leaseVersion)
		if err != nil {
			return 0, uuid.Nil, lease, fmt.Errorf("withdraw dedicated lease: %w", err)
		}
		version, err := productaccess.RevokeLeasedAssignment(ctx, tx, a, withdrawn)
		if err != nil {
			return 0, uuid.Nil, lease, fmt.Errorf("revoke dedicated assignment: %w", err)
		}
		return version, a.UserID, lease, nil
	}
	if a.Denied || a.LeaseID != uuid.Nil || a.LeaseVersion != 0 || before.ProductVersion(a.ProductID) != c.productVersion {
		return 0, uuid.Nil, lease, productaccess.ErrConflict
	}
	for _, prev := range before.Assignments {
		if prev.UserID == a.UserID && prev.ProductID == a.ProductID && prev.LeaseID != uuid.Nil {
			return 0, uuid.Nil, lease, productaccess.ErrConflict
		}
	}
	lease, err = store.ReserveDedicatedInTx(ctx, tx, dedicatedOwner(a), a.Version, c.productVersion, c.node, c.ttl, c.quarantine)
	if err != nil {
		return 0, uuid.Nil, lease, fmt.Errorf("reserve dedicated exit: %w", err)
	}
	a.LeaseID, err = uuid.Parse(lease.ID)
	if err != nil || a.LeaseID == uuid.Nil || productaccess.IsSharedTicket(a.LeaseID) {
		return 0, uuid.Nil, lease, productaccess.ErrConflict
	}
	a.LeaseVersion = int64(lease.Version)
	version, err := productaccess.WriteAssignment(ctx, tx, a, change.expected)
	if err != nil {
		return 0, uuid.Nil, lease, fmt.Errorf("attach dedicated lease: %w", err)
	}
	if err = dedicatedEntryGrant(ctx, tx, before, a, version, c.node, lease.ExpiresAt); err != nil {
		return 0, uuid.Nil, lease, err
	}
	return version, a.UserID, lease, nil
}

// Reuse the subscriber gate for the tentative private assignment. The
// public entry stays on a distinct node. The dedicated node is exit-only.
func dedicatedEntryGrant(ctx context.Context, tx pgx.Tx, policy *productaccess.Policy, a productaccess.Assignment, version int64, exit uuid.UUID, until time.Time) error {
	account, _, found, err := users.NewReader(tx).EndpointUser(ctx, a.UserID)
	if err != nil {
		return fmt.Errorf("read dedicated subscriber: %w", err)
	}
	if !found || !slices.Contains(account.EnabledProtocols, "xray") {
		return productaccess.ErrConflict
	}
	if _, err := subscribers.PersonalSourceIdentity(ctx, tx, a.UserID, time.Now().UTC()); err != nil {
		return fmt.Errorf("verify dedicated identity: %w", err)
	}
	for _, b := range policy.Bindings {
		if b.ProductID != a.ProductID || !b.Active || b.NodeID == exit {
			continue
		}
		ok, err := productaccess.LockSharedDirect(ctx, tx, b.BindingID, b.NodeID, b.ProfileID, nil)
		if err != nil {
			return fmt.Errorf("lock dedicated entry: %w", err)
		}
		if !ok {
			continue
		}
		if err := subscribers.LockSourceGrantInputs(ctx, tx, a.UserID, b.ProfileID); err != nil {
			return fmt.Errorf("lock dedicated grants: %w", err)
		}
		grant, err := subscribers.PersonalSourceGrant(ctx, tx, a.UserID, b.BindingID, b.NodeID, time.Now().UTC())
		if errors.Is(err, subscribers.ErrPersonalSourceDenied) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check dedicated grants: %w", err)
		}
		if grant.ID == a.ID && grant.Version == version && grant.UserID == a.UserID && grant.ProductID == a.ProductID &&
			grant.LeaseID == a.LeaseID && grant.LeaseVersion == a.LeaseVersion && (grant.ExpiresAt.IsZero() || !until.After(grant.ExpiresAt)) {
			return nil
		}
	}
	return productaccess.ErrConflict
}
