package amneziawg

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevicePSKNeighborKeyLoss(t *testing.T) {
	for _, mode := range []string{"other owner", "same owner", "all access", "tampered peer", "changed interface"} {
		t.Run(mode, func(t *testing.T) {
			key, digest := devicePSKFixture(31)
			keys := map[string]string{testWGPubKeyB: key}
			path := filepath.Join(t.TempDir(), "awg0.conf")
			in := validInbound()
			in.Interface = "awg0"
			a := New(Config{ConfigPath: path, Inbound: in, MultiDevice: true, DevicePSK: func(pub string) (string, error) { return keys[pub], nil }}, slog.New(slog.DiscardHandler))
			grant := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}
			neighbor := UserDeviceSet{UserID: "bob", Version: 1, Devices: []UserDevice{{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43", PSKSHA256: digest}}}
			if mode == "same owner" {
				grant.Devices = append(grant.Devices, neighbor.Devices...)
			} else if err := a.SyncUserDevices(neighbor); err != nil {
				t.Fatal("set up neighbor")
			}
			if err := a.SyncUserDevices(grant); err != nil {
				t.Fatal("set up revoked peer")
			}
			read := func(file string) string {
				t.Helper()
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal("read synthetic config")
				}
				return string(data)
			}
			initial := read(path)
			delete(keys, testWGPubKeyB)
			if mode == "other owner" {
				attempt := UserDeviceSet{UserID: "other", Version: 1, Devices: []UserDevice{{DeviceID: "other", PublicKey: testWGPubKeyC, AllowedIP: "10.66.66.44"}}}
				if err := a.SyncUserDevices(attempt); !errors.Is(err, ErrDevicePSK) || read(path) != initial {
					t.Fatal("allowed unrelated expansion with missing key")
				}
			}
			if mode == "tampered peer" || mode == "changed interface" {
				replacement, _ := devicePSKFixture(32)
				changed := strings.Replace(initial, key, replacement, 1)
				if mode == "changed interface" {
					changed = "# replaced\n" + initial
				}
				if changed == initial || os.WriteFile(path, []byte(changed), 0600) != nil {
					t.Fatal("change synthetic config")
				}
			}
			a.legacyDropped = true // Skip the unrelated legacy NAT cleanup in this fake CLI.
			syncs := 0
			a.cfg.AwgQuickBin, a.cfg.AwgBin = "synthetic-quick", "synthetic-awg"
			a.cfg.runCmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name + " " + args[0] {
				case "synthetic-quick strip":
					return []byte(read(path)), nil
				case "synthetic-awg syncconf":
					syncs++
					rendered := read(args[2])
					if syncs == 2 && mode == "other owner" {
						if strings.Contains(rendered, "[Peer]") {
							t.Fatal("expected empty roster")
						}
						return nil, nil
					}
					if strings.Contains(rendered, testWGPubKeyA) || !strings.Contains(rendered, "PublicKey = "+testWGPubKeyB+"\nPresharedKey = "+key+"\nAllowedIPs = 10.66.66.43/32\n") || strings.Count(rendered, "[Peer]") != 1 {
						t.Fatal("wrong peer or protection after removal")
					}
					return nil, nil
				default:
					t.Fatal("unexpected interface restart")
					return nil, nil
				}
			}
			remove := func() error {
				if mode == "all access" {
					return a.RemoveUser("alice")
				}
				reduction := UserDeviceSet{UserID: "alice", Version: 2}
				if mode == "same owner" {
					reduction.Devices = neighbor.Devices
				}
				return a.SyncUserDevices(reduction)
			}
			if mode == "tampered peer" || mode == "changed interface" {
				if err := remove(); !errors.Is(err, ErrDevicePSK) || syncs != 0 {
					t.Fatal("unverified local file reached syncconf")
				}
				if os.WriteFile(path, []byte(initial), 0600) != nil {
					t.Fatal("restore verified fixture")
				}
			}
			if err := remove(); err != nil || syncs != 1 {
				t.Fatal("key loss blocked independent withdrawal")
			}
			if strings.Contains(read(a.statePath()), key) {
				t.Fatal("key persisted in journal")
			}
			if mode == "other owner" {
				if err := a.SyncUserDevices(neighbor); !errors.Is(err, ErrDevicePSK) {
					t.Fatal("missing key bypassed replay gate")
				}
				if err := a.SyncUserDevices(UserDeviceSet{UserID: "bob", Version: 2}); err != nil {
					t.Fatal("next withdrawal blocked")
				}
			}
		})
	}
}

func TestDevicePSKInterruptedReduction(t *testing.T) {
	for _, mode := range []string{"pure", "replacement", "damaged removed key"} {
		t.Run(mode, func(t *testing.T) {
			keyA, hashA := devicePSKFixture(31)
			keyB, hashB := devicePSKFixture(32)
			keys := map[string]string{testWGPubKeyA: keyA, testWGPubKeyB: keyB}
			path := filepath.Join(t.TempDir(), "awg0.conf")
			in := validInbound()
			in.Interface = "awg0"
			cfg := Config{ConfigPath: path, Inbound: in, MultiDevice: true, DevicePSK: func(pub string) (string, error) { return keys[pub], nil }}
			a := New(cfg, slog.New(slog.DiscardHandler))
			alice := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42", PSKSHA256: hashA}}}
			bob := UserDeviceSet{UserID: "bob", Version: 1, Devices: []UserDevice{{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43", PSKSHA256: hashB}}}
			if a.SyncUserDevices(alice) != nil || a.SyncUserDevices(bob) != nil {
				t.Fatal("setup failed")
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal("read original synthetic config")
			}
			removal := UserDeviceSet{UserID: "alice", Version: 2}
			if mode == "replacement" {
				removal.Devices = []UserDevice{{DeviceID: "new", PublicKey: testWGPubKeyC, AllowedIP: "10.66.66.44"}}
			}
			syncs := 0
			transferred := false
			fake := func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name + " " + args[0] {
				case "synthetic-quick up":
					return []byte("already exists"), errors.New("already up")
				case "synthetic-quick strip":
					return os.ReadFile(path)
				case "synthetic-awg syncconf":
					syncs++
					if syncs == 1 {
						return nil, context.DeadlineExceeded
					}
					b, err := os.ReadFile(args[2])
					if err != nil || strings.Contains(string(b), testWGPubKeyA) || strings.Contains(string(b), testWGPubKeyC) || !strings.Contains(string(b), "PresharedKey = "+keyB+"\n") {
						t.Fatal("incorrect roster on retry")
					}
					transferred = true
					return nil, nil
				}
				t.Fatal("unexpected command")
				return nil, nil
			}
			cfg.AwgQuickBin, cfg.AwgBin, cfg.runCmd = "synthetic-quick", "synthetic-awg", fake
			a.cfg.AwgQuickBin, a.cfg.AwgBin, a.cfg.runCmd = cfg.AwgQuickBin, cfg.AwgBin, fake
			if err := a.SyncUserDevices(removal); !errors.Is(err, context.DeadlineExceeded) || syncs != 1 {
				t.Fatal("expected interrupted sync")
			}
			delete(keys, testWGPubKeyB)
			if mode == "damaged removed key" {
				changed := strings.Replace(string(before), keyA, "invalid", 1)
				if changed == string(before) || os.WriteFile(path, []byte(changed), 0600) != nil {
					t.Fatal("prepare discarded block")
				}
			}
			if mode == "replacement" {
				if err := a.SyncUserDevices(removal); !errors.Is(err, ErrDevicePSK) || syncs != 1 {
					t.Fatal("mixed retry applied a new peer without the provider")
				}
			}
			previous := interfaceExists
			interfaceExists = func(string) bool { return true }
			t.Cleanup(func() { interfaceExists = previous })
			a = New(cfg, slog.New(slog.DiscardHandler))
			a.legacyDropped = true
			if err := a.Start(t.Context()); err != nil {
				t.Fatal("restart blocked withdrawal")
			}
			if !transferred || syncs != 2 || a.removalPending["alice"] || a.removalOnly["alice"] != 0 {
				t.Fatal("withdrawal not confirmed after recovery")
			}
			if mode == "replacement" {
				if err := a.SyncUserDevices(removal); !errors.Is(err, ErrMultiDeviceVersion) {
					t.Fatal("unconfirmed replacement replayed after recovery")
				}
				if err := a.ApplyUserDeviceSnapshot(UserDeviceSet{UserID: "alice", Version: 3}); err != nil || syncs != 3 {
					t.Fatal("could not accept newer explicit withdrawal after startup")
				}
				keys[testWGPubKeyB] = keyB
				restored := New(cfg, slog.New(slog.DiscardHandler))
				if restored.multiVersions["alice"] != 3 || len(restored.multiPeers["alice"]) != 0 || len(restored.multiPeers["bob"]) != 1 {
					t.Fatal("recovery did not persist the empty roster and neighbor")
				}
			}
		})
	}
}
