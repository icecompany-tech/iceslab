package exitrights

import (
	"slices"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

// DedicatedPreview is an observation, never a grant. Even an empty result
// cannot replace the conflict checks in the transaction that reserves a node.
type DedicatedPreview struct {
	InventoryStatus  string `json:"inventoryStatus" enum:"ready,stale,unsupported,unknown"`
	ConfirmedIPs     int    `json:"confirmedIPs" minimum:"0"`
	SharedAddresses  int64  `json:"sharedAddresses" minimum:"0"`
	OtherLeases      int64  `json:"otherLeases" minimum:"0"`
	DedicatedLeases  int64  `json:"dedicatedLeases" minimum:"0"`
	Cascades         int64  `json:"cascades" minimum:"0"`
	NativeLinks      int64  `json:"nativeLinks" minimum:"0"`
	OrdinaryBindings int64  `json:"ordinaryBindings" minimum:"0"`
}

func confirmedDedicatedIPs(inv addressinventory.Inventory) []string {
	if inv.Status != "ready" {
		return nil
	}
	ips := make([]string, 0, len(inv.Addresses))
	for _, a := range inv.Addresses {
		if dedicatedHost(a) {
			ips = append(ips, a.PublicIP)
		}
	}
	slices.Sort(ips)
	return slices.Compact(ips)
}
