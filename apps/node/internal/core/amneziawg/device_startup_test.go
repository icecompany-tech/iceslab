package amneziawg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestDeviceStartupBothSlots(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	cfg := Config{MultiDevice: true, ConfigPath: filepath.Join(dir, "awg0.conf"), Inbound: InboundConfig{Interface: "awg0"}}
	before := interfaceExists
	interfaceExists = func(string) bool { return false }
	t.Cleanup(func() { interfaceExists = before })
	single := map[string]string{"binding-a": "profile-a"}
	dual := map[string]string{"binding-b": "profile-b", "binding-a": "profile-a"}
	a := New(cfg, logger)
	if err := a.PrepareDeviceStartup(single); err != nil {
		t.Fatal(err)
	}
	a = New(cfg, logger)
	if err := a.PrepareDeviceStartup(dual); err != nil {
		t.Fatal(err)
	}
	for i, s := range []struct {
		binding, net string
		generation   int
	}{{"binding-a", "10.66.66.", 1}, {"binding-b", "10.67.67.", 3}} {
		if err := a.ApplyInbound(51820+i, inboundJSON(t, s.binding, s.generation, fixtureWire(t))); err != nil {
			t.Fatal(err)
		}
		for _, user := range []struct{ name, key, host string }{{"owner", testWGPubKeyA, "42"}, {"neighbor", testWGPubKeyB, "43"}} {
			set := UserDeviceSet{UserID: user.name, Version: 6, Devices: []UserDevice{{DeviceID: "phone", PublicKey: user.key, AllowedIP: s.net + user.host}}}
			if err := a.ApplyBindingDeviceSnapshot(s.binding, set); err != nil {
				t.Fatal(err)
			}
		}
		if err := a.ApplyBindingDeviceSnapshot(s.binding, UserDeviceSet{UserID: "owner", Version: 7}); err != nil {
			t.Fatal(err)
		}
	}
	original := func(path string) []byte {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	first, third := original(a.statePath()), original(a.v3.statePath())
	legacy := cfg
	legacy.MultiDevice = false
	if New(legacy, logger).PrepareDeviceStartup(nil) == nil {
		t.Fatal("legacy startup accepted")
	}
	for _, invalid := range []map[string]string{single, {"binding-a": "changed", "binding-b": "profile-b"}} {
		if New(cfg, logger).PrepareDeviceStartup(invalid) == nil {
			t.Fatal("scope changed")
		}
	}
	if !bytes.Equal(first, original(a.statePath())) || !bytes.Equal(third, original(a.v3.statePath())) {
		t.Fatal("rejected startup mutated journals")
	}
	a = New(cfg, logger)
	if err := a.PrepareDeviceStartup(dual); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, slot := range a.both() {
		network := []string{"10.66.66.", "10.67.67."}[i]
		stale := UserDeviceSet{UserID: "owner", Version: 6, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: network + "42"}}}
		if err := a.ApplyBindingDeviceSnapshot(slot.inboundID, stale); !errors.Is(err, ErrMultiDeviceVersion) {
			t.Fatalf("stale replay slot %d", i)
		}
		if err := slot.AddUser(coreUserForMultiTest("owner", testWGPubKeyA, network+"42")); !errors.Is(err, ErrMultiDeviceConflict) {
			t.Fatalf("legacy replay slot %d: %v", i, err)
		}
		body := original(slot.cfg.ConfigPath)
		if bytes.Contains(body, []byte(testWGPubKeyA)) || !bytes.Contains(body, []byte(testWGPubKeyB)) {
			t.Fatal("roster changed")
		}
	}
	for _, file := range []string{a.statePath(), a.v3.statePath(), filepath.Join(dir, scopeFile)} {
		data := original(file)
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if New(cfg, logger).PrepareDeviceStartup(dual) == nil {
			t.Fatal("missing state accepted")
		}
		if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if New(cfg, logger).PrepareDeviceStartup(dual) == nil {
			t.Fatal("foreign state accepted")
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeviceStartupUnitPrivacy(t *testing.T) {
	const good = "StandardError=null\nLoadState=loaded\nStandardOutput=null\n"
	logger := slog.New(slog.DiscardHandler)
	prev := interfaceExists
	interfaceExists = func(string) bool { return false }
	t.Cleanup(func() { interfaceExists = prev })
	for _, iface := range []string{"awg0", V3Interface} {
		t.Run(iface, func(t *testing.T) {
			dir := t.TempDir()
			var restarts int
			output := good
			cfg := Config{MultiDevice: true, Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(dir, "awg0.conf"), AwgQuickBin: "synthetic", SystemctlBin: "systemctl",
				runCmd: func(_ context.Context, bin string, args ...string) ([]byte, error) {
					if bin != "systemctl" {
						t.Fatal("unexpected helper")
					}
					if args[0] == "restart" {
						restarts++
						return nil, nil
					}
					if len(args) != 3 || args[0] != "show" || args[1] != "--property=LoadState,StandardOutput,StandardError" {
						t.Fatal("unexpected probe")
					}
					if args[2] == "awg-quick@"+iface+".service" {
						return []byte(output), nil
					}
					return []byte(good), nil
				}}
			profiles := map[string]string{"a": "b"}
			for _, bad := range []string{"", "StandardError=null\nStandardOutput=null\n", "StandardOutput=null\nLoadState=loaded\nStandardError=journal\n", "LoadState=loaded\nStandardError=null\nStandardOutput=journal\n", good + "StandardOutput=null\n"} {
				output = bad
				if New(cfg, logger).PrepareDeviceStartup(profiles) == nil || DeviceScopePresent(cfg.ConfigPath) {
					t.Fatal("unsafe unit enrolled")
				}
			}
			output = good
			a := New(cfg, logger)
			if err := a.PrepareDeviceStartup(profiles); err != nil {
				t.Fatal(err)
			}
			output = ""
			if a.restartViaSystemctl(t.Context(), iface) == nil || restarts != 0 {
				t.Fatal("unprotected unit restart")
			}
			output = good
			if a.restartViaSystemctl(t.Context(), iface) != nil || restarts != 1 {
				t.Fatal("protected unit unavailable")
			}
		})
	}
}
