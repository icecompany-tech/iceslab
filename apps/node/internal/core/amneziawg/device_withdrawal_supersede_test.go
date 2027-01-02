package amneziawg

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBindingDeviceWithdrawalSupersededByEmptySnapshot(t *testing.T) {
	for _, phase := range []string{"partial withdrawal", "empty withdrawal"} {
		t.Run(phase, func(t *testing.T) {
			const binding = "binding-1"
			path := filepath.Join(t.TempDir(), "awg0.conf")
			a := newMultiDeviceTestAdapter(t, path)
			a.cfg.Inbound.Interface = "awg0"
			if err := a.ApplyInbound(51820, inboundJSON(t, binding, 1, nil)); err != nil {
				t.Fatal("could not configure the synthetic binding")
			}
			digest, err := a.BindingDigestForBinding(binding)
			if err != nil {
				t.Fatal("could not compute the synthetic binding digest")
			}
			initial := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{
				{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"},
				{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43"},
			}}
			neighbor := UserDeviceSet{UserID: "neighbor", Version: 1, Devices: []UserDevice{
				{DeviceID: "phone", PublicKey: testWGPubKeyC, AllowedIP: "10.66.66.44"},
			}}
			for _, set := range []UserDeviceSet{initial, neighbor} {
				if err := a.ApplyBindingDeviceSnapshotWithDigest(binding, set, digest); err != nil {
					t.Fatal("could not configure the synthetic devices")
				}
			}
			read := func(file string) []byte {
				t.Helper()
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal("could not read the synthetic AWG state or config")
				}
				return data
			}
			assertState := func(version uint64, pending bool, deviceCount int) {
				t.Helper()
				var st savedState
				if err := json.Unmarshal(read(a.statePath()), &st); err != nil {
					t.Fatal("could not decode the saved AWG state")
				}
				if st.InboundID != binding || st.MultiVersions[initial.UserID] != version ||
					st.RemovalPending[initial.UserID] != pending || len(st.MultiPeers[initial.UserID]) != deviceCount ||
					st.MultiVersions[neighbor.UserID] != neighbor.Version || len(st.MultiPeers[neighbor.UserID]) != 1 {
					t.Fatal("unexpected revision, pending withdrawal or peer roster on disk")
				}
			}
			interrupted := UserDeviceSet{UserID: initial.UserID, Version: 2}
			var interruptedDigest string
			if phase == "partial withdrawal" {
				interrupted.Devices = initial.Devices[1:]
				interruptedDigest = digest
			}
			withdrawal := UserDeviceSet{UserID: initial.UserID, Version: 7}
			live := string(read(path))
			var syncs int
			// Only the operation and a safe error category may cross the CLI boundary.
			failure := errors.New("synthetic syncconf failure")
			if phase == "partial withdrawal" {
				failure = errors.Join(failure, context.DeadlineExceeded)
			}
			a.cfg.AwgQuickBin, a.cfg.AwgBin = "synthetic-quick", "synthetic-awg"
			a.cfg.runCmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name + " " + args[0] {
				case "synthetic-quick strip":
					return read(path), nil
				case "synthetic-awg syncconf":
					syncs++
					if args[1] != "awg0" {
						t.Fatal("withdrawal applied on a different interface")
					}
					if syncs == 1 {
						assertState(interrupted.Version, true, len(interrupted.Devices))
						return nil, failure
					}
					assertState(withdrawal.Version, true, 0)
					live = string(read(args[2]))
					return nil, nil
				default:
					t.Fatal("unexpected command or interface restart in the synthetic withdrawal")
					return nil, nil
				}
			}
			applyErr := a.ApplyBindingDeviceSnapshotWithDigest(binding, interrupted, interruptedDigest)
			if applyErr == nil || !strings.Contains(applyErr.Error(), "awg syncconf") ||
				errors.Is(applyErr, failure) || awgCommandErrorContains(applyErr, "synthetic syncconf failure") ||
				errors.Is(applyErr, context.DeadlineExceeded) != (phase == "partial withdrawal") {
				t.Fatal("expected a sanitized syncconf failure with the correct timeout category")
			}
			if syncs != 1 || countPeerBlocks(live) != 3 {
				t.Fatal("the failed sync changed the live roster")
			}
			otherOwner := UserDeviceSet{UserID: neighbor.UserID, Version: withdrawal.Version}
			newNonempty := initial
			newNonempty.Version = withdrawal.Version
			stale := UserDeviceSet{UserID: initial.UserID, Version: initial.Version}
			for _, check := range []struct {
				binding, digest string
				set             UserDeviceSet
				want            error
			}{
				{"unknown-binding", "", withdrawal, ErrMultiDeviceNotFound},
				{binding, "", otherOwner, ErrMultiDeviceUnconfirmed},
				{binding, digest, newNonempty, ErrMultiDeviceUnconfirmed},
				{binding, "", newNonempty, ErrBindingDigestInvalid},
				{binding, digest, withdrawal, ErrBindingDigestInvalid},
				{binding, "", stale, ErrMultiDeviceVersion},
			} {
				if err := a.ApplyBindingDeviceSnapshotWithDigest(check.binding, check.set, check.digest); !errors.Is(err, check.want) {
					t.Fatalf("supersession guard returned %v, want %v", err, check.want)
				}
			}
			assertState(interrupted.Version, true, len(interrupted.Devices))
			if syncs != 1 {
				t.Fatal("a refused command reached syncconf")
			}
			if err := a.ApplyBindingDeviceSnapshotWithDigest(binding, withdrawal, ""); err != nil {
				t.Fatalf("newer empty snapshot could not supersede the pending withdrawal: %v", err)
			}
			assertState(withdrawal.Version, false, 0)
			for _, config := range []string{live, string(read(path))} {
				if countPeerBlocks(config) != 1 || strings.Contains(config, testWGPubKeyA) ||
					strings.Contains(config, testWGPubKeyB) || !strings.Contains(config, testWGPubKeyC) {
					t.Fatal("full withdrawal changed the neighboring peer or left an old device")
				}
			}
			if err := a.ApplyBindingDeviceSnapshotWithDigest(binding, interrupted, interruptedDigest); !errors.Is(err, ErrMultiDeviceVersion) {
				t.Fatal("superseded snapshot was accepted")
			}
			if err := a.ApplyBindingDeviceSnapshotWithDigest(binding, withdrawal, ""); err != nil || syncs != 2 {
				t.Fatal("confirmed withdrawal replay performed another sync or failed")
			}
		})
	}
}
