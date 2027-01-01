package exitrights

import (
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

// DedicatedAddress belongs to a node reservation. It is neither a separate
// lease nor evidence that the user can send traffic through this address.
type DedicatedAddress struct {
	ID       string
	PublicIP string
	Primary  bool
}

func dedicatedHost(a addressinventory.Address) bool {
	return a.Up && a.Kind == "host" && a.State == "confirmed" && a.PublicIP != ""
}

// Select by host identity even when two interfaces share the same public NAT.
// A caller may pin the observed IP as an additional check, never as an ID.
func selectDedicatedAddress(inv addressinventory.Inventory, id, ip string) (DedicatedAddress, error) {
	if inv.Status != "ready" || (id == "" && ip != "") {
		return DedicatedAddress{}, ErrUnconfirmed
	}
	var result DedicatedAddress
	seen := make(map[string]bool, len(inv.Addresses))
	for _, a := range inv.Addresses {
		if seen[a.ID] {
			return DedicatedAddress{}, ErrLeaseConflict
		}
		seen[a.ID] = true
		if !dedicatedHost(a) {
			continue
		}
		uid, err := uuid.Parse(a.ID)
		if err != nil || uid == uuid.Nil || uid.String() != a.ID {
			return DedicatedAddress{}, ErrUnconfirmed
		}
		if _, err := canonicalPublicIP(a.PublicIP); err != nil {
			return DedicatedAddress{}, ErrUnconfirmed
		}
		if id != "" && a.ID != id {
			continue
		}
		if result.ID != "" {
			return DedicatedAddress{}, ErrLeaseConflict
		}
		if ip != "" && a.PublicIP != ip {
			return DedicatedAddress{}, ErrIPMismatch
		}
		result = DedicatedAddress{ID: a.ID, PublicIP: a.PublicIP, Primary: true}
	}
	if result.ID == "" {
		return DedicatedAddress{}, ErrUnconfirmed
	}
	return result, nil
}
