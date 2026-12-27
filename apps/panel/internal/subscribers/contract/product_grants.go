package contract

import (
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// bindingReach holds the original per-squad grants and one policy snapshot.
// Load once for the whole roster, but evaluate personal grants separately.
type bindingReach struct {
	bySquad  map[uuid.UUID][]catalog.ServedBinding
	products *productaccess.Policy
}

// forUser narrows existing grants. A membership alone cannot grant a product:
// the squad must already reach this exact binding through a permitted host.
func (r bindingReach) forUser(user uuid.UUID, memberships []uuid.UUID, at time.Time) map[uuid.UUID][]catalog.ServedBinding {
	out := make(map[uuid.UUID][]catalog.ServedBinding)
	type managedGrant struct {
		binding catalog.ServedBinding
		squads  []uuid.UUID
	}
	managed := make(map[uuid.UUID]*managedGrant)
	for _, group := range memberships {
		for _, b := range r.bySquad[group] {
			grant := managed[b.ID]
			if grant == nil {
				if !r.products.Managed(b.ID) {
					out[group] = append(out[group], b)
					continue
				}
				grant = &managedGrant{binding: b}
				managed[b.ID] = grant
			}
			grant.squads = append(grant.squads, group)
		}
	}
	for _, grant := range managed {
		b := grant.binding
		if user == uuid.Nil || b.Protocol != "xray" ||
			!r.products.AllowedFor(user, b.ID, b.NodeID, b.ProfileID, memberships, grant.squads, at) {
			continue
		}
		for _, group := range grant.squads {
			out[group] = append(out[group], b)
		}
	}
	return out
}
