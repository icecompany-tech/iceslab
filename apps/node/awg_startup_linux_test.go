//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
	"github.com/icecompany-tech/iceslab/apps/node/internal/server"
)

func TestAWGStartupLegacyWithoutDeviceScope(t *testing.T) {
	unsetAWGStartupEnv(t)
	t.Setenv("AMNEZIAWG_BIN", emptyExecutable(t, "awg"))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	got, err := startupAWGAt(logger, "", filepath.Join(t.TempDir(), "awg0.conf"))
	if err != nil || got == nil {
		t.Fatal("legacy startup failed")
	}
	defer got.close()
	if got.adapter == nil || got.devices != nil {
		t.Fatal("legacy startup unexpectedly enabled AWG device delivery")
	}
}

func TestAWGStartupWithoutBinaryHasNoAdapter(t *testing.T) {
	unsetAWGStartupEnv(t)
	t.Setenv("AMNEZIAWG_BIN", filepath.Join(t.TempDir(), "missing-awg"))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	got, err := startupAWGAt(logger, "", filepath.Join(t.TempDir(), "awg0.conf"))
	if err != nil || got == nil {
		t.Fatal("startup without AWG binary failed")
	}
	defer got.close()
	if got.adapter != nil || got.devices != nil {
		t.Fatal("missing AWG binary registered an adapter")
	}
}

func TestAWGStartupDeviceScope(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	profileA, bindingA := uuid.New(), uuid.New()
	profileB, bindingB := uuid.New(), uuid.New()
	keyDir := t.TempDir()
	if err := os.Chmod(keyDir, 0o700); err != nil {
		t.Fatal("chmod device key directory")
	}
	awgBin := emptyExecutable(t, "awg")
	quickBin := emptyExecutable(t, "awg-quick")
	systemctlBin := emptyExecutable(t, "systemctl")
	pin := hex.EncodeToString(bytesForAWGStartupPin())
	t.Setenv("NODE_AWG_DEVICE_KEY_DIR", keyDir)
	t.Setenv("AMNEZIAWG_BIN", awgBin)
	t.Setenv("AMNEZIAWG_QUICK_BIN", quickBin)
	t.Setenv("SYSTEMCTL_BIN", systemctlBin)
	t.Setenv("AMNEZIAWG_INTERFACE", "awg0")
	t.Setenv("NODE_AWG_DEVICES", profileA.String()+":"+bindingA.String()+","+profileB.String()+":"+bindingB.String())

	for _, enabled := range []string{profileA.String() + ":" + bindingA.String(), os.Getenv("NODE_AWG_DEVICES")} {
		t.Setenv("NODE_AWG_DEVICES", enabled)
		got, err := startupAWGAt(logger, pin, filepath.Join(t.TempDir(), "awg0.conf"))
		if err != nil || got == nil {
			t.Fatal("enabled startup failed")
		}
		defer got.close()
		t.Setenv("AMNEZIAWG_INTERFACE", "awg9")
		if other, err := startupAWGAt(logger, pin, filepath.Join(t.TempDir(), "awg9.conf")); err == nil || other != nil {
			t.Fatal("unprotected custom service unit accepted")
		}
		t.Setenv("AMNEZIAWG_INTERFACE", "awg0")
		if got.adapter == nil || got.devices == nil {
			t.Fatal("enabled startup did not return adapter and device scope")
		}
		if got.devices.Adapter() != got.adapter {
			t.Fatal("device scope is not registered on the startup adapter")
		}
		count := 0
		adapters := buildAdapters(logger, got.adapter)
		if _, err := server.New(server.Config{Logger: logger, Payload: &payload.Payload{PanelClientFingerprint: pin}, Adapters: adapters, AWGDevices: got.devices}); err != nil {
			t.Fatal("server refused the agent's device scope")
		}
		for _, adapter := range adapters {
			if adapter.Engine() == "amneziawg" {
				if adapter != got.devices.Adapter() {
					t.Fatal("wrong adapter registered")
				}
				count++
			}
		}
		if count != 1 || len(got.profiles) != 1+strings.Count(enabled, ",") {
			t.Fatal("missing or duplicate registration")
		}
		got.close()
	}
}

func TestAWGStartupRejectsIncompleteOrMalformedSettings(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	validProfile, validBinding := uuid.New(), uuid.New()
	validScope := validProfile.String() + ":" + validBinding.String()
	keyDir := t.TempDir()
	if err := os.Chmod(keyDir, 0o700); err != nil {
		t.Fatal("chmod device key directory")
	}
	keyLink := filepath.Join(t.TempDir(), "key-link")
	if err := os.Symlink(keyDir, keyLink); err != nil {
		t.Fatal("create synthetic key directory symlink")
	}
	awgBin := emptyExecutable(t, "awg")
	quickBin := emptyExecutable(t, "awg-quick")
	systemctlBin := emptyExecutable(t, "systemctl")
	notExecutable := filepath.Join(t.TempDir(), "not-executable")
	if err := os.WriteFile(notExecutable, nil, 0o600); err != nil {
		t.Fatal("create non-executable synthetic binary")
	}
	validPin := hex.EncodeToString(bytesForAWGStartupPin())

	cases := []struct {
		name    string
		devices string
		keyDir  string
		pin     string
		bin     string
		quick   string
		ctl     string
	}{
		{name: "devices only", devices: validScope, keyDir: "", pin: validPin, bin: awgBin},
		{name: "key directory only", devices: "", keyDir: keyDir, pin: validPin, bin: awgBin},
		{name: "both explicitly empty", devices: "", keyDir: "", pin: validPin, bin: awgBin},
		{name: "malformed uuid", devices: "not-a-pair", keyDir: keyDir, pin: validPin, bin: awgBin},
		{name: "uppercase uuid", devices: strings.ToUpper(validScope), keyDir: keyDir, pin: validPin, bin: awgBin},
		{name: "duplicate pair", devices: validScope + "," + validScope, keyDir: keyDir, pin: validPin, bin: awgBin},
		{name: "duplicate profile", devices: validProfile.String() + ":" + uuid.New().String() + "," + validProfile.String() + ":" + uuid.New().String(), keyDir: keyDir, pin: validPin, bin: awgBin},
		{name: "zero uuid", devices: uuid.Nil.String() + ":" + validBinding.String(), keyDir: keyDir, pin: validPin, bin: awgBin},
		{name: "empty pin", devices: validScope, keyDir: keyDir, pin: "", bin: awgBin},
		{name: "zero pin", devices: validScope, keyDir: keyDir, pin: strings.Repeat("0", sha256.Size*2), bin: awgBin},
		{name: "symlink key directory", devices: validScope, keyDir: keyLink, pin: validPin, bin: awgBin},
		{name: "short pin", devices: validScope, keyDir: keyDir, pin: "00", bin: awgBin},
		{name: "missing executable", devices: validScope, keyDir: keyDir, pin: validPin, bin: filepath.Join(t.TempDir(), "missing-awg")},
		{name: "missing quick executable", devices: validScope, keyDir: keyDir, pin: validPin, bin: awgBin, quick: filepath.Join(t.TempDir(), "missing-awg-quick")},
		{name: "missing systemctl executable", devices: validScope, keyDir: keyDir, pin: validPin, bin: awgBin, ctl: filepath.Join(t.TempDir(), "missing-systemctl")},
		{name: "non-executable binary", devices: validScope, keyDir: keyDir, pin: validPin, bin: notExecutable},
		{name: "empty assigned executable", devices: validScope, keyDir: keyDir, pin: validPin, bin: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			unsetAWGStartupEnv(t)
			t.Setenv("NODE_AWG_DEVICES", tc.devices)
			t.Setenv("NODE_AWG_DEVICE_KEY_DIR", tc.keyDir)
			t.Setenv("AMNEZIAWG_BIN", tc.bin)
			quick := quickBin
			if tc.quick != "" {
				quick = tc.quick
			}
			ctl := systemctlBin
			if tc.ctl != "" {
				ctl = tc.ctl
			}
			t.Setenv("AMNEZIAWG_QUICK_BIN", quick)
			t.Setenv("SYSTEMCTL_BIN", ctl)
			t.Setenv("AMNEZIAWG_INTERFACE", "awg0")
			if got, err := startupAWGAt(logger, tc.pin, filepath.Join(t.TempDir(), "awg0.conf")); err == nil || got != nil {
				if got != nil {
					got.close()
				}
				t.Fatal("invalid AWG startup settings were accepted")
			}
		})
	}
}

func unsetAWGStartupEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"NODE_AWG_DEVICE_NFT_SHA256", "NODE_AWG_DEVICE_LEASE_INTERFACE",
		"NODE_AWG_DEVICES", "NODE_AWG_DEVICE_KEY_DIR", "AMNEZIAWG_BIN",
		"AMNEZIAWG_QUICK_BIN", "SYSTEMCTL_BIN", "AMNEZIAWG_INTERFACE",
	} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal("unset AWG startup environment")
		}
	}
}

func emptyExecutable(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatal("create synthetic executable")
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal("chmod synthetic executable")
	}
	return path
}

func bytesForAWGStartupPin() []byte {
	var pin [sha256.Size]byte
	for i := range pin {
		pin[i] = byte(i + 1)
	}
	return pin[:]
}
