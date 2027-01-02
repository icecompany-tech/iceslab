package amneziawg

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestBindingDeviceWithdrawalSurvivesInterruptedApply(t *testing.T) {
	for _, phase := range []string{"before persistence", "after persistence", "lost peer reply", "after peer apply"} {
		t.Run(phase, func(t *testing.T) {
			const binding = "binding-1"
			path := filepath.Join(t.TempDir(), "awg0.conf")
			cfg := Config{Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: path, MultiDevice: true}
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			a := New(cfg, logger)
			if err := a.ApplyInbound(51820, inboundJSON(t, binding, 1, nil)); err != nil {
				t.Fatal("could not set up the AWG binding")
			}
			initial := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{
				{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"},
				{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43"},
			}}
			if err := a.ApplyBindingDeviceSnapshot(binding, initial); err != nil {
				t.Fatal("could not set up both devices")
			}
			if err := a.AddUser(core.User{UserID: "neighbor", AmneziaWGPublicKey: testWGPubKeyC, AmneziaWGAllowedIP: "10.66.66.44"}); err != nil {
				t.Fatal("could not set up the neighboring peer")
			}
			next := UserDeviceSet{UserID: initial.UserID, Version: 2, Devices: initial.Devices[1:]}
			read := func(file string) string {
				t.Helper()
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal("could not read the synthetic AWG file")
				}
				return string(data)
			}
			assertPeers := func(config string, wantPhone bool) {
				t.Helper()
				wantCount := 2
				if wantPhone {
					wantCount++
				}
				if countPeerBlocks(config) != wantCount ||
					strings.Contains(config, testWGPubKeyA) != wantPhone ||
					!strings.Contains(config, testWGPubKeyB) ||
					!strings.Contains(config, testWGPubKeyC) {
					t.Fatalf("unexpected peer roster, wanted revoked device present=%t", wantPhone)
				}
			}
			live := read(path)
			var syncCalls int
			var fault = true
			cfg.AwgBin, cfg.AwgQuickBin = "synthetic-awg", "synthetic-quick"
			cfg.runCmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name + " " + args[0] {
				case "synthetic-quick up":
					return []byte("already exists"), errors.New("synthetic interface already up")
				case "synthetic-quick strip":
					return []byte(read(path)), nil
				case "iptables -t":
					return nil, errors.New("synthetic legacy rule absent")
				case "synthetic-awg syncconf":
					syncCalls++
					// Check the state at the kernel boundary, even on a failed
					// apply. The existing interface still uses its old roster.
					saved := New(Config{Inbound: cfg.Inbound, ConfigPath: path, MultiDevice: true}, logger)
					if saved.multiVersions[next.UserID] != next.Version || !saved.removalPending[next.UserID] {
						t.Fatal("kernel apply ran before recording the withdrawal")
					}
					if fault && phase == "after persistence" {
						return nil, errors.New("synthetic tool failure before peer apply")
					}
					live = read(args[2])
					if fault && phase == "lost peer reply" {
						return nil, errors.New("synthetic lost response after peer apply")
					}
					return nil, nil
				default:
					t.Fatal("unexpected command in AWG withdrawal fixture")
					return nil, nil
				}
			}
			cfg.writeStateFile = func(file string, body []byte, mode os.FileMode) error {
				if fault && (phase == "before persistence" || phase == "after peer apply" && syncCalls > 0) {
					return errors.New("synthetic state write failure")
				}
				return atomicfile.Write(file, body, mode)
			}
			a = New(cfg, logger)
			if err := a.ApplyBindingDeviceSnapshot(binding, next); err == nil {
				t.Fatal("an interrupted withdrawal returned a receipt")
			}
			assertPeers(live, phase == "before persistence" || phase == "after persistence")
			fault = false
			if phase == "before persistence" {
				assertPeers(read(path), true)
				if syncCalls != 0 {
					t.Fatal("a failed initial write reached the kernel")
				}
				if err := a.ApplyBindingDeviceSnapshot(binding, next); err != nil {
					t.Fatal("exact retry after write failure did not complete")
				}
			} else {
				a = New(cfg, logger)
				if !a.removalPending[next.UserID] {
					t.Fatal("restart lost the pending withdrawal")
				}
				if phase == "after persistence" {
					// An exact replay cannot acknowledge a version just
					// because its desired roster was already stored.
					before := syncCalls
					fault = true
					if err := a.ApplyBindingDeviceSnapshot(binding, next); err == nil || syncCalls != before+1 {
						t.Fatal("exact replay did not retry the failed peer apply")
					}
					fault = false
				}
				before := syncCalls
				if err := a.Start(t.Context()); err != nil || syncCalls != before+1 {
					t.Fatal("startup did not synchronize the preexisting interface")
				}
			}
			assertPeers(live, false)
			assertPeers(read(path), false)
			if !errors.Is(a.ApplyBindingDeviceSnapshot(binding, initial), ErrMultiDeviceVersion) {
				t.Fatal("old set restored the removed device")
			}
			changed := initial
			changed.Version = next.Version
			if !errors.Is(a.ApplyBindingDeviceSnapshot(binding, changed), ErrMultiDeviceVersion) {
				t.Fatal("different request reused the withdrawal revision")
			}
			before := syncCalls
			if err := a.ApplyBindingDeviceSnapshot(binding, next); err != nil || syncCalls != before {
				t.Fatal("confirmed replay was not idempotent")
			}
		})
	}
}
