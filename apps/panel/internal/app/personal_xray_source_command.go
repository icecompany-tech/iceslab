package app

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// The worker and projection own a Repeatable Read or Serializable transaction.
// On recheck the result is an upper bound: never extend an ACK's earlier expiry.
func resolvePersonalCommand(ctx context.Context, tx pgx.Tx, userID, bindingID, nodeID uuid.UUID, revision int64, now time.Time) (wire.PersonalSourceCommand, productaccess.PersonalReceipt, error) {
	if tx == nil || userID == uuid.Nil || bindingID == uuid.Nil || nodeID == uuid.Nil || revision <= 0 || now.IsZero() {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, subscribers.ErrPersonalSourceDenied
	}
	snapshot, err := addressinventory.New(tx).VerifiedSnapshot(ctx, nodeID, now)
	if err != nil {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, personalXrayError(err)
	}
	supported, multi, err := fleet.SourceCapabilities(ctx, tx, nodeID)
	if err != nil {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, personalXrayError(err)
	}
	if !supported {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, subscribers.ErrPersonalSourceDenied
	}
	// The current Xray adapter replaces the subject's whole scope on this
	// node. Refuse to displace an independent ordinary admission. Bindings on
	// other nodes remain available and are reconciled independently.
	ordinary, err := subscribers.DesiredNodeMembership(ctx, tx, userID, nodeID, now)
	if err != nil {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, personalXrayError(err)
	}
	if ordinary == nil || ordinary.Action != subscribers.MembershipRemove || ordinary.Add != nil || ordinary.CascadeAdd != nil {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, subscribers.ErrPersonalSourceDenied
	}
	grant, source, err := personalXrayEvidence(ctx, tx, userID, bindingID, nodeID, snapshot, now)
	if err != nil {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, err
	}
	policy, err := productaccess.Load(ctx, tx)
	if err != nil {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, personalXrayError(err)
	}
	binding, ok := sourceBinding(policy, grant, bindingID, nodeID, now, multi)
	if !ok || (productaccess.IsSharedTicket(grant.LeaseID) && !multi) {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, subscribers.ErrPersonalSourceDenied
	}
	identity, err := subscribers.PersonalSourceIdentity(ctx, tx, userID, now)
	if err != nil || ctx.Err() != nil {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, personalXrayError(err)
	}
	return personalCommandFor(grant, binding, source, identity, revision, snapshot.ObservedAt, now)
}

// One product must resolve to one active binding globally. A second active
// personal grant on this node would make the user's source ambiguous.
func sourceBinding(policy *productaccess.Policy, grant productaccess.Assignment, bindingID, nodeID uuid.UUID, now time.Time, multi bool) (productaccess.Binding, bool) {
	var selected productaccess.Binding
	products := make(map[uuid.UUID]bool)
	for _, b := range policy.Bindings {
		if !b.Active {
			continue
		}
		if b.NodeID == nodeID {
			products[b.ProductID] = true
		}
		if b.ProductID != grant.ProductID {
			continue
		}
		if selected.BindingID != uuid.Nil || b.BindingID != bindingID || b.NodeID != nodeID || b.Version <= 0 {
			return productaccess.Binding{}, false
		}
		selected = b
	}
	if selected.BindingID == uuid.Nil {
		return productaccess.Binding{}, false
	}

	found := false
	for _, a := range policy.Assignments {
		if a.Revoked && a.LeaseID == grant.LeaseID {
			return productaccess.Binding{}, false
		}
		if !products[a.ProductID] || a.Revoked || a.Denied ||
			(a.LeaseID == uuid.Nil && a.LeaseVersion == 0) || (!a.ExpiresAt.IsZero() && !now.Before(a.ExpiresAt)) {
			continue
		}
		// A multi-source adapter isolates users, never two scopes for one user.
		if multi && a.UserID != uuid.Nil && a.UserID != grant.UserID && a.SquadID == uuid.Nil && a.LeaseID != grant.LeaseID && a.ID != grant.ID {
			continue
		}
		if found || a.UserID != grant.UserID || a.ID != grant.ID || a.ProductID != grant.ProductID || a.SquadID != uuid.Nil ||
			a.Version != grant.Version || a.LeaseID != grant.LeaseID || a.LeaseVersion != grant.LeaseVersion {
			return productaccess.Binding{}, false
		}
		found = true
	}
	return selected, found
}

func personalCommandFor(grant productaccess.Assignment, binding productaccess.Binding, source exitrights.PersonalSource, identity uuid.UUID, revision int64, observedAt string, now time.Time) (wire.PersonalSourceCommand, productaccess.PersonalReceipt, error) {
	addr, valid := personalXrayLocal(source, grant.ExpiresAt, now)
	addressID, idErr := uuid.Parse(source.AddressID)
	observed, timeErr := time.Parse(time.RFC3339Nano, observedAt)
	if !valid || idErr != nil || addressID == uuid.Nil || addressID.String() != source.AddressID ||
		timeErr != nil || observed.After(now) {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, subscribers.ErrPersonalSourceDenied
	}

	// PersonalSourceGrant has already intersected assignment and user expiry.
	// Truncate to wire milliseconds before checking validity, never round up.
	expires := min(now.Add(90*time.Second).UnixMilli(), observed.Add(addressinventory.MaxAge).UnixMilli(), source.ExpiresAt.UnixMilli())
	if !grant.ExpiresAt.IsZero() {
		expires = min(expires, grant.ExpiresAt.UnixMilli())
	}
	cmd := wire.PersonalSourceCommand{
		UserID: grant.UserID.String(), BindingID: binding.BindingID.String(), XrayUUID: identity.String(),
		LocalIP: addr.String(), Revision: revision, LeaseID: grant.LeaseID.String(),
		LeaseVersion: grant.LeaseVersion, ExpiresAt: expires,
	}
	if cmd.Validate(now) != nil {
		return wire.PersonalSourceCommand{}, productaccess.PersonalReceipt{}, subscribers.ErrPersonalSourceDenied
	}
	return cmd, productaccess.PersonalReceipt{
		AssignmentID: grant.ID, BindingID: binding.BindingID, UserID: grant.UserID, NodeID: binding.NodeID,
		LeaseID: grant.LeaseID, XrayUUID: identity, AddressID: addressID, AssignmentVersion: grant.Version,
		BindingVersion: binding.Version, LeaseVersion: grant.LeaseVersion, Revision: revision, ExpiresAt: expires,
	}, nil
}
