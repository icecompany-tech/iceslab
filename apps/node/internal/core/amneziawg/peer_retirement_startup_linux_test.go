//go:build linux

package amneziawg

import (
	"context"
	"errors"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestPeerRetirementStartup(t *testing.T) {
	oldAbsent := peerInterfaceAbsent
	peerInterfaceAbsent = func(string) bool { return false }
	oldInterfaceExists := interfaceExists
	interfaceExists = func(string) bool { return false }
	t.Cleanup(func() {
		peerInterfaceAbsent = oldAbsent
		interfaceExists = oldInterfaceExists
	})

	prepareInterrupted := func() (*Adapter, *peerDevice, core.User, []string, map[string]string) {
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
		next := alice
		next.AmneziaWGPublicKey = testWGPubKeyC
		next.AmneziaWGAllowedIP = "10.66.66.4"
		writes, removals := device.writes, device.removals
		device.fail = true
		device.ignoreRemoval = true
		if err := a.SetUserAccess(next, ids, false); err == nil || device.writes != writes+1 || device.removals != removals+1 {
			t.Fatal("interrupted rotation did not lose syncconf and targeted removal")
		}
		actual := clonePeerTable(device.table)
		if actual[testWGPubKeyA] == "" || actual[testWGPubKeyB] == "" || len(actual) != 2 {
			t.Fatal("interrupted rotation changed the live old roster")
		}
		return a, device, next, ids, actual
	}

	allowStartupCommands := func(a *Adapter) {
		t.Helper()
		prior := a.cfg.runCmd
		alreadyUp := true
		a.cfg.runCmd = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == a.cfg.AwgQuickBin && len(args) == 2 && args[0] == "up" {
				if alreadyUp {
					return []byte("RTNETLINK answers: File already exists"), errors.New("fixture interface already exists")
				}
				alreadyUp = true
				return nil, nil
			}
			if name == "iptables" || name == "ip" {
				return nil, errors.New("fixture command unavailable")
			}
			return prior(ctx, name, args...)
		}
	}

	a, _, next, ids, actual := prepareInterrupted()
	restarted := New(a.cfg, a.logger)
	restarted.v3 = nil
	restartedDevice := attachPeerDevice(t, restarted)
	restartedDevice.table = clonePeerTable(actual)
	allowStartupCommands(restarted)
	if err := restarted.Start(context.Background()); err != nil {
		t.Fatal("startup did not recover the interrupted retirement")
	}
	restarted.mu.Lock()
	started := restarted.started
	restarted.mu.Unlock()
	if _, found := restartedDevice.table[testWGPubKeyA]; found ||
		restartedDevice.table[testWGPubKeyB] != actual[testWGPubKeyB] ||
		restartedDevice.table[testWGPubKeyC] != next.AmneziaWGAllowedIP+"/32" ||
		len(restartedDevice.table) != 2 || len(restarted.peerRetirements) != 0 || !started ||
		!restarted.UserAccessMatches(next, ids) {
		t.Fatal("startup resurrected A or failed to preserve B")
	}

	a, _, _, _, actual = prepareInterrupted()
	foreign := clonePeerTable(actual)
	foreign[testWGPubKeyB] = "10.66.66.99/32"
	restarted = New(a.cfg, a.logger)
	restarted.v3 = nil
	restartedDevice = attachPeerDevice(t, restarted)
	restartedDevice.table = clonePeerTable(foreign)
	allowStartupCommands(restarted)
	writes := restartedDevice.writes
	if err := restarted.Start(context.Background()); err == nil {
		t.Fatal("startup accepted a foreign peer table")
	}
	if restartedDevice.writes != writes || !peerTablesEqual(restartedDevice.table, foreign) {
		t.Fatal("foreign restart table was mutated")
	}
}
