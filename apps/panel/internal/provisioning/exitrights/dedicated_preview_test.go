package exitrights

import (
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

func TestDedicatedPreviewConfirmedAddresses(t *testing.T) {
	address := func(ip string) addressinventory.Address {
		return addressinventory.Address{Up: true, State: "confirmed", Kind: "host", PublicIP: ip}
	}
	down, tunnel, suspect := address("192.0.2.1"), address("192.0.2.2"), address("192.0.2.3")
	down.Up, tunnel.Kind, suspect.State = false, "tunnel", "conflict"
	snapshot := addressinventory.Inventory{Status: "ready", Addresses: []addressinventory.Address{
		address("203.0.113.2"), address("203.0.113.1"), address("203.0.113.2"), down, tunnel, suspect,
	}}
	if !slices.Equal(confirmedDedicatedIPs(snapshot), []string{"203.0.113.1", "203.0.113.2"}) {
		t.Fatal("preview must count confirmed NAT addresses once and ignore unavailable sources")
	}
	for _, state := range []string{"unknown", "stale", "unsupported", ""} {
		snapshot.Status = state
		if len(confirmedDedicatedIPs(snapshot)) != 0 {
			t.Fatal("unavailable inventory confirmed an address")
		}
	}
}
