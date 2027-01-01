package exitrights

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

func TestDedicatedSelection(t *testing.T) {
	primary := addressinventory.Address{
		ID: "a1b2c3d4-e5f6-4789-8abc-def012345678", Interface: "eth0",
		LocalIP: "10.0.0.10", PrefixLength: 24, Up: true, Kind: "host", PublicIP: "8.8.4.4", State: "confirmed",
	}
	other := addressinventory.Address{
		ID: "b1c2d3e4-f5a6-4798-8bca-ef0123456789", Interface: "eth1",
		LocalIP: "10.0.1.10", PrefixLength: 24, Up: true, Kind: "host", PublicIP: "1.1.1.1", State: "confirmed",
	}
	const missing = "c1d2e3f4-a5b6-4879-8cab-f0123456789a"
	down, tunnel, unconfirmed, noPublic := other, other, other, other
	down.Up = false
	tunnel.Kind = "tunnel"
	unconfirmed.State = "unverified"
	noPublic.PublicIP = ""
	down.ID = "d1e2f3a4-b5c6-4897-8abc-0123456789ab"
	tunnel.ID = "e1f2a3b4-c5d6-4978-8bca-123456789abc"
	unconfirmed.ID = "f1a2b3c4-d5e6-4987-8cab-23456789abcd"
	noPublic.ID = "a2b3c4d5-e6f7-4798-8abc-3456789abcde"

	sameNAT := other
	sameNAT.PublicIP = primary.PublicIP
	duplicate := other
	duplicate.ID = primary.ID

	single := []addressinventory.Address{primary}
	multiple := []addressinventory.Address{primary, other}
	wantPrimary := DedicatedAddress{ID: primary.ID, PublicIP: primary.PublicIP, Primary: true}
	wantOther := DedicatedAddress{ID: other.ID, PublicIP: other.PublicIP, Primary: true}
	wantNAT := DedicatedAddress{ID: sameNAT.ID, PublicIP: sameNAT.PublicIP, Primary: true}
	for _, tc := range []struct {
		name, status string
		addresses    []addressinventory.Address
		id, ip       string
		want         DedicatedAddress
	}{
		{name: "only eligible host", status: "ready", addresses: []addressinventory.Address{down, tunnel, primary, unconfirmed, noPublic}, want: wantPrimary},
		{name: "explicit second host", status: "ready", addresses: multiple, id: other.ID, want: wantOther},
		{name: "explicit matching IP", status: "ready", addresses: multiple, id: other.ID, ip: other.PublicIP, want: wantOther},
		{name: "explicit identity behind shared NAT", status: "ready", addresses: []addressinventory.Address{primary, sameNAT}, id: sameNAT.ID, ip: sameNAT.PublicIP, want: wantNAT},
		{name: "two eligible hosts", status: "ready", addresses: multiple},
		{name: "two eligible hosts behind shared NAT", status: "ready", addresses: []addressinventory.Address{primary, sameNAT}},
		{name: "IP without ID", status: "ready", addresses: single, ip: primary.PublicIP},
		{name: "mismatched IP", status: "ready", addresses: multiple, id: primary.ID, ip: other.PublicIP},
		{name: "non-exact IP", status: "ready", addresses: single, id: primary.ID, ip: primary.PublicIP + " "},
		{name: "missing selected ID", status: "ready", addresses: single, id: missing},
		{name: "duplicate selected ID", status: "ready", addresses: []addressinventory.Address{primary, duplicate}, id: primary.ID, ip: primary.PublicIP},
		{name: "selected host is down", status: "ready", addresses: []addressinventory.Address{primary, down}, id: down.ID},
		{name: "selected address is a tunnel", status: "ready", addresses: []addressinventory.Address{primary, tunnel}, id: tunnel.ID},
		{name: "selected address is unconfirmed", status: "ready", addresses: []addressinventory.Address{primary, unconfirmed}, id: unconfirmed.ID},
		{name: "selected host has no public IP", status: "ready", addresses: []addressinventory.Address{primary, noPublic}, id: noPublic.ID},
		{name: "empty inventory", status: "ready"},
		{name: "stale inventory", status: "stale", addresses: single, id: primary.ID},
		{name: "unsupported inventory", status: "unsupported", addresses: single, id: primary.ID},
		{name: "unknown inventory", status: "unknown", addresses: single, id: primary.ID},
	} {
		inv := addressinventory.Inventory{
			NodeID: "f2a3b4c5-d6e7-4890-8abc-456789abcdef", Status: tc.status,
			Addresses: tc.addresses,
		}
		got, err := selectDedicatedAddress(inv, tc.id, tc.ip)
		if tc.want == (DedicatedAddress{}) {
			if err == nil || got != (DedicatedAddress{}) {
				t.Errorf("%s: expected a refusal with no address", tc.name)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: expected the selected primary address and its inventory ID", tc.name)
		}
	}
}
