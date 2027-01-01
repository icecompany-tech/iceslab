//go:build linux

package amneziawg

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestAWGAccountRetirementRetry(t *testing.T) {
	oldAbsent := peerInterfaceAbsent
	peerInterfaceAbsent = func(string) bool { return false }
	t.Cleanup(func() { peerInterfaceAbsent = oldAbsent })

	setup := func() (*Adapter, *peerDevice, core.User, []string) {
		t.Helper()
		a, _ := twoInterfaceAdapter(t)
		if err := a.ApplyInbound(51820, inboundJSON(t, "first", 1, nil)); err != nil {
			t.Fatal("prepare AWG binding")
		}
		a.v3 = nil
		device := attachPeerDevice(t, a)
		alice := core.User{UserID: "alice", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.2"}
		bob := core.User{UserID: "bob", AmneziaWGPublicKey: testWGPubKeyB, AmneziaWGAllowedIP: "10.66.66.3"}
		ids := []string{"first"}
		if err := a.SetUserAccess(alice, ids, false); err != nil {
			t.Fatal("install A")
		}
		if err := a.SetUserAccess(bob, ids, false); err != nil {
			t.Fatal("install B")
		}
		return a, device, alice, ids
	}

	a, device, alice, ids := setup()
	oldA := device.table[testWGPubKeyA]
	oldB := device.table[testWGPubKeyB]
	writes, removals := device.writes, device.removals
	if !a.UserAccessMatches(alice, ids) || device.writes != writes || device.removals != removals ||
		device.table[testWGPubKeyA] != oldA || device.table[testWGPubKeyB] != oldB {
		t.Fatal("read-only access check changed the peer device")
	}

	next := alice
	next.AmneziaWGPublicKey = testWGPubKeyC
	next.AmneziaWGAllowedIP = "10.66.66.4"
	device.ignore = true
	device.ignoreRemoval = true
	if err := a.SetUserAccess(next, ids, false); err == nil || device.removals != removals+1 ||
		device.table[testWGPubKeyA] != oldA || device.table[testWGPubKeyB] != oldB {
		t.Fatal("first failed rotation did not retain A and B")
	}

	device.ignoreRemoval = false
	if err := a.SetUserAccess(next, ids, true); err == nil || device.removals != removals+2 ||
		device.table[testWGPubKeyA] != "" || device.table[testWGPubKeyB] != oldB ||
		len(device.table) != 1 {
		t.Fatal("recovery did not retire only A when syncconf remained ineffective")
	}
	device.ignore = false
	if err := a.SetUserAccess(next, ids, true); err != nil || !a.UserAccessMatches(next, ids) ||
		device.table[testWGPubKeyC] != next.AmneziaWGAllowedIP+"/32" || device.table[testWGPubKeyB] != oldB ||
		len(device.table) != 2 {
		t.Fatal("repaired retry did not restore A beside B")
	}

	for _, foreign := range []struct {
		name string
		edit func(map[string]string, string)
	}{
		{"address", func(table map[string]string, _ string) { table[testWGPubKeyB] = "10.66.66.99/32" }},
		{"key", func(table map[string]string, address string) {
			delete(table, testWGPubKeyB)
			table[testWGPubKeyC] = address
		}},
	} {
		t.Helper()
		a, device, alice, ids = setup()
		oldA, oldB = device.table[testWGPubKeyA], device.table[testWGPubKeyB]
		next = alice
		next.AmneziaWGPublicKey = testWGPubKeyC
		next.AmneziaWGAllowedIP = "10.66.66.4"
		device.ignore = true
		device.ignoreRemoval = true
		if err := a.SetUserAccess(next, ids, false); err == nil {
			t.Fatalf("first %s rotation unexpectedly succeeded", foreign.name)
		}
		foreign.edit(device.table, oldB)
		changed := clonePeerTable(device.table)
		device.ignoreRemoval = false
		device.ignore = false
		removals = device.removals
		writes = device.writes
		if err := a.SetUserAccess(next, ids, true); err == nil || device.writes != writes || device.removals != removals ||
			!peerTablesEqual(device.table, changed) || device.table[testWGPubKeyA] != oldA {
			t.Fatalf("foreign B %s drift was not refused safely", foreign.name)
		}
	}

	a, device, alice, ids = setup()
	next = alice
	next.AmneziaWGPublicKey = testWGPubKeyC
	next.AmneziaWGAllowedIP = "10.66.66.4"
	device.ignore = true
	device.ignoreRemoval = true
	if err := a.SetUserAccess(next, ids, false); err == nil {
		t.Fatal("server-key rotation unexpectedly succeeded")
	}
	before := clonePeerTable(device.table)
	writes, removals = device.writes, device.removals
	device.publicKey = "wrong-server-key"
	device.ignore = false
	device.ignoreRemoval = false
	if err := a.SetUserAccess(next, ids, true); err == nil || device.writes != writes || device.removals != removals ||
		!peerTablesEqual(device.table, before) {
		t.Fatal("server identity drift was not refused during recovery without device mutation")
	}

	a, device, alice, ids = setup()
	next = alice
	next.AmneziaWGPublicKey = testWGPubKeyC
	next.AmneziaWGAllowedIP = "10.66.66.4"
	device.ignore = true
	device.ignoreRemoval = true
	if err := a.SetUserAccess(next, ids, false); err == nil {
		t.Fatal("restart rotation unexpectedly succeeded")
	}
	actualBeforeRestart := clonePeerTable(device.table)
	restarted := New(a.cfg, a.logger)
	restarted.v3 = nil
	restartedDevice := attachPeerDevice(t, restarted)
	restartedDevice.table = actualBeforeRestart
	if restarted.UserAccessMatches(next, ids) {
		t.Fatal("restart confirmed the logical roster against the stale device")
	}
	restartedDevice.ignore = false
	restartedDevice.ignoreRemoval = false
	if err := restarted.SetUserAccess(next, ids, true); err != nil ||
		restartedDevice.table[testWGPubKeyA] != "" ||
		restartedDevice.table[testWGPubKeyB] != device.table[testWGPubKeyB] ||
		restartedDevice.table[testWGPubKeyC] != next.AmneziaWGAllowedIP+"/32" ||
		len(restartedDevice.table) != 2 {
		t.Fatal("restart recovery resurrected A or lost B")
	}
}

func clonePeerTable(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func peerTablesEqual(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}
