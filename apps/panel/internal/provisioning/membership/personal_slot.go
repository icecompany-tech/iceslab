package membership

import (
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// A personal revision owns the entire user/node slot. Never turn its missing
// ordinary scope into a bulk removal or append the binding to a Direct grant.
// Bulk refusals are a validated subset of the users actually sent.
func ordinaryRoster(rows []subscribers.InboundRosterEntry, personal []productaccess.PersonalReceipt, node uuid.UUID) []subscribers.InboundRosterEntry {
	owners := make(map[string]bool)
	for _, r := range personal {
		if r.NodeID == node {
			owners[r.UserID.String()] = true
		}
	}
	if len(owners) == 0 {
		return rows
	}
	out := make([]subscribers.InboundRosterEntry, 0, len(rows))
	for _, row := range rows {
		if !owners[row.Request.UserID] {
			out = append(out, row)
		}
	}
	return out
}

// Only the personal worker may grant access. A fresh matching ACK allows
// ordinary delivery to leave that one slot alone, never to extend its TTL.
func currentPersonalSlot(r productaccess.PersonalReceipt, grant productaccess.Assignment, policy *productaccess.Policy,
	identity uuid.UUID, source exitrights.PersonalSource, inventory addressinventory.Inventory, now time.Time, multi bool) bool {
	command := wire.PersonalSourceCommand{
		UserID: r.UserID.String(), BindingID: r.BindingID.String(), XrayUUID: r.XrayUUID.String(),
		LocalIP: source.LocalIP, Revision: r.Revision, LeaseID: r.LeaseID.String(),
		LeaseVersion: r.LeaseVersion, ExpiresAt: r.ExpiresAt,
	}
	if r.Pending || command.Validate(now) != nil || r.XrayUUID != identity ||
		r.AssignmentID == uuid.Nil || r.AssignmentID != grant.ID || r.AssignmentVersion <= 0 || r.AssignmentVersion != grant.Version ||
		grant.UserID != r.UserID || grant.SquadID != uuid.Nil || grant.Revoked || grant.Denied ||
		r.LeaseID != grant.LeaseID || grant.LeaseVersion != r.LeaseVersion ||
		r.AddressID == uuid.Nil || r.AddressID.String() != source.AddressID || source.ExpiresAt.UnixMilli() < r.ExpiresAt ||
		(!grant.ExpiresAt.IsZero() && grant.ExpiresAt.UnixMilli() < r.ExpiresAt) ||
		!singlePersonalSlot(r, grant.ProductID, policy, now, multi) {
		return false
	}
	observed, err := time.Parse(time.RFC3339Nano, inventory.ObservedAt)
	if err != nil || observed.After(now) || observed.Add(addressinventory.MaxAge).UnixMilli() < r.ExpiresAt ||
		inventory.Status != "ready" || inventory.NodeID != r.NodeID.String() {
		return false
	}
	found := false
	for _, a := range inventory.Addresses {
		if a.ID == source.AddressID || a.LocalIP == source.LocalIP || a.PublicIP == source.PublicIP {
			if found || a.State != "confirmed" || a.ID != source.AddressID || a.LocalIP != source.LocalIP || a.PublicIP != source.PublicIP {
				return false
			}
			found = true
		}
	}
	return found
}

func singlePersonalSlot(r productaccess.PersonalReceipt, product uuid.UUID, policy *productaccess.Policy, now time.Time, multi bool) bool {
	if policy == nil || product == uuid.Nil || r.BindingID == uuid.Nil || r.BindingVersion <= 0 || r.NodeID == uuid.Nil {
		return false
	}
	products := make(map[uuid.UUID]bool)
	bound := false
	for _, b := range policy.Bindings {
		if !b.Active {
			continue
		}
		if b.NodeID == r.NodeID {
			products[b.ProductID] = true
		}
		if b.ProductID == product {
			if bound || b.NodeID != r.NodeID || b.BindingID != r.BindingID || b.Version != r.BindingVersion {
				return false
			}
			bound = true
		}
	}
	found := false
	for _, a := range policy.Assignments {
		if a.Revoked && a.LeaseID == r.LeaseID {
			return false
		}
		if !products[a.ProductID] || a.Revoked || a.Denied ||
			(a.LeaseID == uuid.Nil && a.LeaseVersion == 0) || (!a.ExpiresAt.IsZero() && !now.Before(a.ExpiresAt)) {
			continue
		}
		// A multi-source adapter may isolate another user's distinct personal
		// lease. It must still fail closed for a duplicate grant of this user or
		// for the same lease identity appearing under another user.
		if multi && a.UserID != uuid.Nil && a.UserID != r.UserID && a.SquadID == uuid.Nil && a.LeaseID != r.LeaseID && a.ID != r.AssignmentID {
			continue
		}
		if found || a.UserID != r.UserID || a.ProductID != product || a.ID != r.AssignmentID || a.Version != r.AssignmentVersion ||
			a.SquadID != uuid.Nil || a.LeaseID != r.LeaseID || a.LeaseVersion != r.LeaseVersion {
			return false
		}
		found = true
	}
	return bound && found
}

// Invalidation commits before the transport call. A timeout must leave the
// pending obligation visible to the personal worker for a fresh grant or revoke.
func settlePersonalSlot(r productaccess.PersonalReceipt, current bool, invalidate func() (int64, error), remove func(int64) error) (deliveryResult, error) {
	if current && !r.Pending {
		return deliveryResult{State: "personal-retained", Revision: r.Revision}, nil
	}
	revision, err := invalidate()
	if err != nil {
		return deliveryResult{}, err
	}
	if revision <= r.Revision {
		return deliveryResult{}, errors.New("personal withdrawal requires a newer revision")
	}
	if err := remove(revision); err != nil {
		return deliveryResult{}, err
	}
	return deliveryResult{State: "acknowledged", Action: string(subscribers.MembershipRemove), Revision: revision}, nil
}
