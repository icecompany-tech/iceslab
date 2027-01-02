package mirror

import (
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// Two minutes allows a missed publisher tick at its maximum 60s interval.
const productAccessFreshness = 2 * time.Minute

func (s Subscriber) productAllowsHost(h *indexedHost, granting []string, now time.Time) bool {
	return s.bindingAllowed(h, granting, now, true)
}

// Only the prior snapshot comparison may use immutable rules without the
// live generation check. It can veto a selection, never authorize a render.
func (s Subscriber) priorAllowsHost(h *indexedHost, granting []string, now time.Time) bool {
	return s.bindingAllowed(h, granting, now, false)
}

func (s Subscriber) bindingAllowed(h *indexedHost, granting []string, now time.Time, requireCurrent bool) bool {
	if s.productAccess == nil {
		// A request prepared on v1 before the first managed build has no
		// binding policy with which to make a current authorization decision.
		return s.managedSeen == nil || !s.managedSeen.Load()
	}
	binding, err := uuid.Parse(h.BindingID)
	if err != nil || binding == uuid.Nil || binding.String() != h.BindingID {
		// Without a canonical binding id a catalog with managed entries cannot
		// distinguish a legacy host from an incorrectly identified managed one.
		return false
	}
	if !s.productAccess.Managed(binding) {
		return true
	}
	if requireCurrent && (s.productCurrent == nil || !s.productCurrent.Load()) ||
		now.Before(s.productCheckedAt) || !now.Before(s.productCheckedAt.Add(productAccessFreshness)) {
		return false
	}
	// The initial product gate covers only direct Xray bindings. Changes to
	// protocol and path kind must not turn a managed binding into a legacy one.
	switch h.endpointKind() {
	case "vless", "trojan", "vmess", "socks", "http":
	default:
		return false
	}
	if h.ChainGate != "" || h.CascadeID != "" {
		return false
	}
	user, userErr := uuid.Parse(s.User.ID)
	node, nodeErr := uuid.Parse(h.NodeID)
	profile, profileErr := uuid.Parse(h.ProfileID)
	if userErr != nil || nodeErr != nil || profileErr != nil ||
		user == uuid.Nil || node == uuid.Nil || profile == uuid.Nil ||
		user.String() != s.User.ID || node.String() != h.NodeID || profile.String() != h.ProfileID {
		return false
	}
	memberships, ok := productSquadIDs(s.memberships)
	if !ok {
		return false
	}
	grantingIDs, ok := productSquadIDs(granting)
	if !ok {
		return false
	}
	policy := s.productAccess
	if h.Kind == "vless" && h.endpointKind() == "vless" {
		policy = s.personalHostPolicy(user, binding, node, profile, now)
		if policy == nil {
			return false
		}
	}
	return policy.AllowedFor(user, binding, node, profile, memberships, grantingIDs, now)
}

// personalHostPolicy applies the exception only to this projected VLESS
// endpoint. The shared policy (including old private tombstones) must keep
// blocking ordinary grants, other hosts and renders after the ACK deadline.
func (s Subscriber) personalHostPolicy(user, binding, node, profile uuid.UUID, now time.Time) *productaccess.Policy {
	policy := s.productAccess
	index := slices.IndexFunc(policy.Assignments, func(a productaccess.Assignment) bool {
		return a.UserID == user && a.PersonalBindingID == binding
	})
	if index < 0 {
		return policy
	}
	row := policy.Assignments[index]
	credential, err := uuid.Parse(s.User.Credentials.XrayUUID)
	if err != nil || credential == uuid.Nil || credential.String() != s.User.Credentials.XrayUUID ||
		row.ID == uuid.Nil || row.Version <= 0 || row.ProductID == uuid.Nil ||
		row.Denied || row.Revoked || row.SquadID != uuid.Nil || row.LeaseID == uuid.Nil ||
		row.LeaseVersion <= 0 || row.PersonalUntil <= now.UnixMilli() ||
		(!row.ExpiresAt.IsZero() && row.PersonalUntil > row.ExpiresAt.UnixMilli()) {
		return nil
	}

	// Personal source control covers one user/node slot, with exactly one
	// active binding for its product. Never select the first ambiguous ACK.
	products := make(map[uuid.UUID]bool)
	found := false
	for _, b := range policy.Bindings {
		if !b.Active {
			continue
		}
		if b.NodeID == node {
			products[b.ProductID] = true
		}
		if b.ProductID == row.ProductID {
			if found || b.BindingID != binding || b.NodeID != node || b.ProfileID != profile || b.Version <= 0 {
				return nil
			}
			found = true
		}
	}
	if !found {
		return nil
	}
	for i, a := range policy.Assignments {
		if i == index || a.UserID != user {
			continue
		}
		if a.PersonalBindingID == binding || (products[a.ProductID] && !a.Denied && !a.Revoked &&
			(a.LeaseID != uuid.Nil || a.LeaseVersion != 0) && (a.ExpiresAt.IsZero() || now.Before(a.ExpiresAt))) {
			return nil
		}
	}

	// Only a different, revoked private lease for this same subject and
	// product can be superseded. Leave all deny and grant checks to AllowedFor.
	local := *policy
	local.Assignments = slices.Clone(policy.Assignments)
	local.Assignments[index].LeaseID, local.Assignments[index].LeaseVersion = uuid.Nil, 0
	local.Assignments[index].PersonalBindingID, local.Assignments[index].PersonalUntil = uuid.Nil, 0
	local.Assignments = slices.DeleteFunc(local.Assignments, func(a productaccess.Assignment) bool {
		return a.ProductID == row.ProductID && a.UserID == user && a.SquadID == uuid.Nil &&
			a.Revoked && !a.Denied && a.ID != row.ID && a.LeaseID != uuid.Nil && a.LeaseID != row.LeaseID &&
			a.LeaseVersion > 0 && a.PersonalBindingID == uuid.Nil && a.PersonalUntil == 0
	})
	return &local
}

func productSquadIDs(ids []string) ([]uuid.UUID, bool) {
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed == uuid.Nil || parsed.String() != id {
			return nil, false
		}
		out = append(out, parsed)
	}
	return out, true
}
