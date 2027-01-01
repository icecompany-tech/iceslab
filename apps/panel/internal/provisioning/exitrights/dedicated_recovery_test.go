package exitrights

import (
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

func TestDedicatedSharedRecovery(t *testing.T) {
	now := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	failed := testCandidate("late", "pool", ScopeShared)
	failed.Healthy, failed.DedicatedConflict = false, true
	check := func(label string, c Candidate, edit func(*addressinventory.Inventory), valid bool) {
		t.Helper()
		inv := withRecoveryAddress(addressinventory.Inventory{NodeID: failed.NodeID, Status: "ready", ObservedAt: now.Add(-time.Second).Format(time.RFC3339Nano)}, failed, true, failed.PublicIP, "confirmed")
		inv.Addresses[0].Kind = "host"
		if edit != nil {
			edit(&inv)
		}
		got, err := sharedLostCandidate([]Candidate{c}, failed.ID, inv, now)
		if valid && (err != nil || got != failed.ID) || !valid && (err == nil || got != "") {
			t.Errorf("unexpected recovery decision for %s", label)
		}
	}
	check("live claimed host", failed, nil, true)
	ordinary := failed
	ordinary.DedicatedConflict = false
	check("unhealthy alone", ordinary, nil, false)
	healthy := failed
	healthy.Healthy = true
	check("eligible", healthy, nil, false)
	unconfirmed := failed
	unconfirmed.Confirmed = false
	check("unconfirmed candidate", unconfirmed, nil, false)
	unverified := failed
	unverified.State = AddressUnverified
	check("unverified candidate", unverified, nil, false)
	for label, edit := range map[string]func(*addressinventory.Inventory){
		"wrong node":      func(i *addressinventory.Inventory) { i.NodeID += "x" },
		"wrong public IP": func(i *addressinventory.Inventory) { i.Addresses[0].PublicIP = "8.8.8.8" },
		"disputed":        func(i *addressinventory.Inventory) { i.Addresses[0].State = "conflict" },
		"tunnel":          func(i *addressinventory.Inventory) { i.Addresses[0].Kind = "tunnel" },
		"duplicate":       func(i *addressinventory.Inventory) { i.Addresses = append(i.Addresses, i.Addresses[0]) },
		"expired": func(i *addressinventory.Inventory) {
			i.ObservedAt = now.Add(-addressinventory.MaxAge).Format(time.RFC3339Nano)
		},
		"stale": func(i *addressinventory.Inventory) { i.Status = "stale" },
	} {
		check(label, failed, edit, false)
	}
}
