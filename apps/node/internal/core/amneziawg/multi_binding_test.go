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
)

func TestDeviceSnapshotsAreScopedToOneAWGGeneration(t *testing.T) {
	dir := t.TempDir()
	start := func() *Adapter {
		return New(Config{Inbound: InboundConfig{Interface: "awg0"}, MultiDevice: true, ConfigPath: filepath.Join(dir, "awg0.conf")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	a := start()
	if err := a.ApplyInbound(51820, inboundJSON(t, "b1", 1, nil)); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyInbound(51830, inboundJSON(t, "b3", 3, fixtureWire(t))); err != nil {
		t.Fatal(err)
	}
	set := func(ip string) UserDeviceSet {
		return UserDeviceSet{UserID: "alice", Version: 2, Devices: []UserDevice{
			{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: ip + ".42"},
			{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: ip + ".43"},
		}}
	}
	one, three := set("10.66.66"), set("10.67.67")
	if !errors.Is(a.ApplyBindingDeviceSnapshot("other", one), ErrMultiDeviceNotFound) {
		t.Fatal("unknown binding accepted")
	}
	if !errors.Is(a.ApplyBindingDeviceSnapshot("b3", one), ErrMultiDeviceInvalid) {
		t.Fatal("wrong subnet accepted")
	}
	if err := a.ApplyBindingDeviceSnapshot("b1", one); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyBindingDeviceSnapshot("b3", three); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(a.ApplyInbound(51820, inboundJSON(t, "new", 1, nil)), ErrMultiDeviceConflict) {
		t.Fatal("binding change kept the previous device set")
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name+".conf"))
		if err != nil {
			t.Fatal("missing interface configuration")
		}
		return string(data)
	}
	old1, old3 := read("awg0"), read("awg3")
	if countPeerBlocks(old1) != 2 || countPeerBlocks(old3) != 2 || strings.Contains(old1, "10.67.67.") || strings.Contains(old3, "10.66.66.") || !strings.Contains(old3, "HeaderProtectionKey = ") {
		t.Fatal("device sets crossed generation boundaries")
	}
	a = start()
	three.Version++
	three.Devices = three.Devices[1:]
	if err := a.ApplyBindingDeviceSnapshot("b3", three); err != nil {
		t.Fatal(err)
	}
	now3 := read("awg3")
	if countPeerBlocks(now3) != 1 || strings.Contains(now3, testWGPubKeyA) || !strings.Contains(now3, testWGPubKeyB) || read("awg0") != old1 {
		t.Fatal("3.1 withdrawal changed the wrong peers")
	}
	if err := a.RemoveUser("alice"); err != nil {
		t.Fatal(err)
	}
	if countPeerBlocks(read("awg3")) != 0 || countPeerBlocks(read("awg0")) != 0 {
		t.Fatal("account removal left live peers")
	}
}

func TestDeviceBindingReuse(t *testing.T) {
	cfg := Config{Inbound: InboundConfig{Interface: "awg0"}, MultiDevice: true, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf")}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := New(cfg, logger)
	bind := func(name string) error { return a.ApplyInbound(51820, inboundJSON(t, name, 1, nil)) }
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}
	if bind("a") != nil || a.ApplyBindingDeviceSnapshot("a", UserDeviceSet{UserID: "alice", Version: 4}) != nil {
		t.Fatal("could not set up drained binding")
	}
	if bind("b") != nil || a.ApplyBindingDeviceSnapshot("b", set) != nil {
		t.Fatal("new binding inherited unrelated versions")
	}
	if !errors.Is(a.ApplyUserDeviceSnapshot(set), ErrMultiDeviceConflict) {
		t.Fatal("unscoped snapshot accepted on named binding")
	}
	if err := a.ApplyBindingDeviceSnapshot("b", UserDeviceSet{UserID: "alice", Version: 2}); err != nil {
		t.Fatal(err)
	}
	a = New(cfg, logger)
	if bind("a") != nil {
		t.Fatal("drained interface could not change binding")
	}
	if !errors.Is(a.ApplyBindingDeviceSnapshot("a", set), ErrMultiDeviceVersion) {
		t.Fatal("restart lost old binding fence")
	}
	if !errors.Is(a.ApplyBindingDeviceSnapshot("b", set), ErrMultiDeviceNotFound) {
		t.Fatal("inactive binding accepted devices")
	}
	set.Version = 5
	if err := a.ApplyBindingDeviceSnapshot("a", set); err != nil {
		t.Fatal(err)
	}
	a.cfg.AwgBin = "fixture-awg"
	a.cfg.AwgQuickBin = "fixture-quick"
	a.cfg.runCmd = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("synthetic reload failure")
	}
	if a.RemoveUser("alice") == nil {
		t.Fatal("failed sync reported success")
	}
	a = New(cfg, logger)
	if !errors.Is(bind("b"), ErrMultiDeviceUnconfirmed) {
		t.Fatal("binding changed while removal pending")
	}
	if a.RemoveUser("alice") != nil || bind("b") != nil {
		t.Fatal("binding still blocked after confirmed removal")
	}
}

func TestDeviceBindingRetryAfterWriteFailure(t *testing.T) {
	for _, prior := range []string{"", "a"} {
		t.Run("from_"+prior, func(t *testing.T) {
			cfg := Config{Inbound: InboundConfig{Interface: "awg0"}, MultiDevice: true, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf")}
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			a := New(cfg, logger)
			bind := func(name string) error { return a.ApplyInbound(51820, inboundJSON(t, name, 1, nil)) }
			if prior != "" && bind(prior) != nil {
				t.Fatal("setup failed")
			}
			fail := true
			a.cfg.writeStateFile = func(path string, body []byte, mode os.FileMode) error {
				if fail {
					fail = false
					return errors.New("temporary state failure")
				}
				return os.WriteFile(path, body, mode)
			}
			if bind("b") == nil || fail {
				t.Fatal("missed state failure")
			}
			a = New(cfg, logger)
			if !errors.Is(bind("c"), ErrMultiDeviceUnconfirmed) {
				t.Fatal("unrelated binding bypassed failure")
			}
			if err := bind("b"); err != nil {
				t.Fatalf("same binding retry failed: %v", err)
			}
			a = New(cfg, logger)
			if a.inboundID != "b" || a.inboundUnconfirmed || a.pendingBinding != "" {
				t.Fatal("binding retry did not converge")
			}
		})
	}
}
