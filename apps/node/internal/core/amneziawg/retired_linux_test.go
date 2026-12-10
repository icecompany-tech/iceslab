//go:build linux

package amneziawg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestRetiredPeerChecksBootableConfigAndDurableRoster(t *testing.T) {
	oldAbsent := peerInterfaceAbsent
	peerInterfaceAbsent = func(string) bool { return true }
	t.Cleanup(func() { peerInterfaceAbsent = oldAbsent })
	dir := t.TempDir()
	path := filepath.Join(dir, "awg0.conf")
	a := installedAdapter(t, path, &fakeCLI{})
	if err := a.ApplyInbound(51820, wireFor(t, validInbound())); err != nil {
		t.Fatal(err)
	}
	alice := core.User{UserID: "alice", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.2"}
	bob := core.User{UserID: "bob", AmneziaWGPublicKey: testWGPubKeyB, AmneziaWGAllowedIP: "10.66.66.3"}
	for _, u := range []core.User{alice, bob} {
		if err := a.AddUser(u); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a stop just after the independently rendered hash is durable.
	a.mu.Lock()
	stageErr := a.stageRetirementLocked()
	a.mu.Unlock()
	if stageErr != nil {
		t.Fatal(stageErr)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if a.UserAccessMatches(alice, nil) {
		t.Fatal("cached receipt accepted old roster")
	}
	// A custom additional peer must not be silently deleted on recovery.
	if err := os.WriteFile(path, append(append([]byte{}, original...), []byte("\n[Peer]\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if a.SetUserAccess(alice, nil, false) == nil {
		t.Fatal("accepted unrecognized bootable copy")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("unknown file lost")
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.SetUserAccess(alice, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("retired interface can still be activated")
	}
	if !a.UserAccessMatches(alice, nil) {
		t.Fatal("durable withdrawal not recognized")
	}
	state, err := os.ReadFile(a.statePath())
	if err != nil {
		t.Fatal(err)
	}
	var saved savedState
	if json.Unmarshal(state, &saved) != nil || len(saved.Peers) != 1 || saved.Peers["bob"].PublicKey != bob.AmneziaWGPublicKey {
		t.Fatal("neighbor not preserved")
	}
	// A restored old config must invalidate an already accepted receipt.
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if a.UserAccessMatches(alice, nil) {
		t.Fatal("cached receipt accepted reintroduced bootable config")
	}
	if err := a.SetUserAccess(alice, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("owned bootable copy still present")
	}
	// Losing the ability to persist the remaining roster also blocks ACK.
	if os.Geteuid() != 0 {
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		err := a.SetUserAccess(bob, nil, false)
		if chmodErr := os.Chmod(dir, 0700); chmodErr != nil {
			t.Fatal(chmodErr)
		}
		if err == nil || a.UserAccessMatches(bob, nil) {
			t.Fatal("failed durable update acknowledged")
		}
		if err := a.SetUserAccess(bob, nil, true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAWGBindingGenerationProof(t *testing.T) {
	a, _ := twoInterfaceAdapter(t)
	if err := a.ApplyInbound(51820, inboundJSON(t, "one", 1, nil)); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyInbound(51830, inboundJSON(t, "three", 3, fixtureWire(t))); err != nil {
		t.Fatal(err)
	}
	if !a.CoversAWGSelection([]string{"three", "one"}, true, true) || !a.CoversAWGSelection([]string{"one"}, true, false) || !a.CoversAWGSelection([]string{"three"}, false, true) || !a.CoversAWGSelection(nil, false, false) {
		t.Fatal("valid binding selection rejected")
	}
	if a.CoversAWGSelection([]string{"one"}, true, true) || a.CoversAWGSelection([]string{"three"}, true, false) || a.CoversAWGSelection([]string{"other"}, true, false) || a.v3.CoversAWGSelection(nil, false, false) {
		t.Fatal("unserved generation accepted")
	}
}
