package app

import (
	"net/netip"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestPersonalXrayLocal(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	source := exitrights.PersonalSource{
		AddressID: "synthetic", LocalIP: "10.0.0.5", PublicIP: "198.51.100.8", ExpiresAt: now.Add(time.Minute),
	}
	deadline := now.Add(time.Second)
	addr, ok := personalXrayLocal(source, deadline, now)
	if !ok || addr != netip.MustParseAddr(source.LocalIP) {
		t.Fatal("expected the verified local address, never the public address")
	}
	if addr, ok := personalXrayLocal(source, deadline, deadline); ok || addr.IsValid() {
		t.Fatal("assignment expired during the transaction")
	}
	if addr, ok := personalXrayLocal(source, time.Time{}, source.ExpiresAt); ok || addr.IsValid() {
		t.Fatal("lease expired during the transaction")
	}
	for _, raw := range []string{
		"", "10.0.0.05", "10.0.0.5 ", "::ffff:10.0.0.5", "2001:db8::1", "127.0.0.1", "169.254.1.1",
		"0.0.0.0", "0.1.2.3", "224.1.1.1", "240.0.0.1", "255.255.255.255",
	} {
		source.LocalIP = raw
		if addr, ok := personalXrayLocal(source, deadline, now); ok || addr.IsValid() {
			t.Errorf("accepted invalid local fixture %q", raw)
		}
	}
}

func TestPersonalInventoryMatches(t *testing.T) {
	src := exitrights.PersonalSource{AddressID: "a", LocalIP: "10.0.0.5", PublicIP: "198.51.100.8"}
	snapshot := wire.AddressSnapshot{
		NodeID: "node", Generation: "generation", Revision: "3", ObservedAt: "2026-12-27T10:00:00Z",
		Addresses: []wire.AddressObservation{{ID: src.AddressID, LocalIP: src.LocalIP}, {ID: "b", LocalIP: "10.0.0.6"}},
	}
	current := func() addressinventory.Inventory {
		return addressinventory.Inventory{
			NodeID: snapshot.NodeID, Generation: snapshot.Generation, Revision: snapshot.Revision,
			ObservedAt: snapshot.ObservedAt, Status: "ready",
			Addresses: []addressinventory.Address{
				{ID: src.AddressID, LocalIP: src.LocalIP, PublicIP: src.PublicIP, State: "confirmed"},
				{ID: "b", LocalIP: "10.0.0.6", PublicIP: "198.51.100.9", State: "confirmed"},
			},
		}
	}
	if !personalInventoryMatches(current(), snapshot, src) {
		t.Fatal("current confirmed address rejected")
	}
	for name, change := range map[string]func(*addressinventory.Inventory){
		"failed poll":      func(inv *addressinventory.Inventory) { inv.Status = "stale" },
		"wrong node":       func(inv *addressinventory.Inventory) { inv.NodeID = "other" },
		"generation":       func(inv *addressinventory.Inventory) { inv.Generation = "previous" },
		"revision":         func(inv *addressinventory.Inventory) { inv.Revision = "2" },
		"observed at":      func(inv *addressinventory.Inventory) { inv.ObservedAt = "2026-12-27T10:00:01Z" },
		"conflict":         func(inv *addressinventory.Inventory) { inv.Addresses[0].State = "conflict" },
		"changed public":   func(inv *addressinventory.Inventory) { inv.Addresses[0].PublicIP = "198.51.100.10" },
		"changed local":    func(inv *addressinventory.Inventory) { inv.Addresses[0].LocalIP = "10.0.0.7" },
		"changed id":       func(inv *addressinventory.Inventory) { inv.Addresses[0].ID = "c" },
		"duplicate public": func(inv *addressinventory.Inventory) { inv.Addresses[1].PublicIP = src.PublicIP },
		"duplicate local":  func(inv *addressinventory.Inventory) { inv.Addresses[1].LocalIP = src.LocalIP },
		"duplicate id":     func(inv *addressinventory.Inventory) { inv.Addresses[1].ID = src.AddressID },
		"missing":          func(inv *addressinventory.Inventory) { inv.Addresses = nil },
	} {
		t.Run(name, func(t *testing.T) {
			inv := current()
			change(&inv)
			if personalInventoryMatches(inv, snapshot, src) {
				t.Fatal("inventory mismatch accepted")
			}
		})
	}
}
