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
)

func TestAWGStartupLeaseRejectsInvalidScope(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	profileA, bindingA := uuid.New(), uuid.New()
	profileB, bindingB := uuid.New(), uuid.New()
	validScope := profileA.String() + ":" + bindingA.String()
	twoScopes := validScope + "," + profileB.String() + ":" + bindingB.String()
	keyDir := t.TempDir()
	if err := os.Chmod(keyDir, 0o700); err != nil {
		t.Fatal("chmod device key directory")
	}
	awgBin := emptyExecutable(t, "awg")
	quickBin := emptyExecutable(t, "awg-quick")
	systemctlBin := emptyExecutable(t, "systemctl")
	validDigest := hex.EncodeToString(bytesForAWGStartupPin())

	cases := []struct {
		name    string
		devices string
		digest  string
		iface   string
	}{
		{name: "missing digest", devices: validScope, iface: "awg0"},
		{name: "empty digest", devices: validScope, digest: "", iface: "awg0"},
		{name: "missing interface", devices: validScope, digest: validDigest},
		{name: "empty interface", devices: validScope, digest: validDigest, iface: ""},
		{name: "missing device scope", digest: validDigest, iface: "awg0"},
		{name: "empty device scope", devices: "", digest: validDigest, iface: "awg0"},
		{name: "uppercase digest", devices: validScope, digest: strings.ToUpper(validDigest), iface: "awg0"},
		{name: "zero digest", devices: validScope, digest: strings.Repeat("0", sha256.Size*2), iface: "awg0"},
		{name: "space in digest", devices: validScope, digest: validDigest + " ", iface: "awg0"},
		{name: "invalid interface", devices: validScope, digest: validDigest, iface: "awg1"},
		{name: "two device pairs", devices: twoScopes, digest: validDigest, iface: "awg0"},
		{name: "missing second scope", devices: validScope, digest: validDigest, iface: "awg0,awg3"},
		{name: "duplicate slot", devices: twoScopes, digest: validDigest, iface: "awg3,awg3"},
		{name: "reverse slots", devices: twoScopes, digest: validDigest, iface: "awg3,awg0"},
		{name: "ambiguous slots", devices: twoScopes, digest: validDigest, iface: "awg0, awg3"},
	}

	for _, tc := range cases {
		unsetAWGStartupEnv(t)
		if tc.name != "missing device scope" {
			t.Setenv("NODE_AWG_DEVICES", tc.devices)
		}
		t.Setenv("NODE_AWG_DEVICE_KEY_DIR", keyDir)
		if tc.name != "missing digest" {
			t.Setenv("NODE_AWG_DEVICE_NFT_SHA256", tc.digest)
		}
		if tc.name != "missing interface" {
			t.Setenv("NODE_AWG_DEVICE_LEASE_INTERFACE", tc.iface)
		}
		t.Setenv("AMNEZIAWG_BIN", awgBin)
		t.Setenv("AMNEZIAWG_QUICK_BIN", quickBin)
		t.Setenv("SYSTEMCTL_BIN", systemctlBin)
		t.Setenv("AMNEZIAWG_INTERFACE", "awg0")
		got, err := startupAWGAt(logger, validDigest, filepath.Join(t.TempDir(), "awg0.conf"))
		if err == nil || got != nil {
			if got != nil {
				got.close()
			}
			t.Fatalf("invalid timed AWG startup settings accepted: %s", tc.name)
		}
	}
	for _, iface := range []string{"awg0", "awg3"} {
		t.Setenv("NODE_AWG_DEVICES", validScope)
		t.Setenv("NODE_AWG_DEVICE_NFT_SHA256", validDigest)
		t.Setenv("NODE_AWG_DEVICE_LEASE_INTERFACE", iface)
		got, err := startupAWGAt(logger, validDigest, filepath.Join(t.TempDir(), "awg0.conf"))
		if err != nil || got == nil || got.devices == nil || got.devices.Adapter() != got.adapter || len(got.profiles) != 1 || got.profiles[bindingA.String()] != profileA.String() {
			t.Fatal("single leased startup")
		}
		if _, err := got.devices.WithSecondBinding(profileB, bindingB); err == nil {
			t.Fatal("leased startup fell back to ordinary configuration")
		}
		got.close()
	}
	t.Setenv("NODE_AWG_DEVICES", twoScopes)
	t.Setenv("NODE_AWG_DEVICE_LEASE_INTERFACE", "awg0,awg3")
	dual, err := startupAWGAt(logger, validDigest, filepath.Join(t.TempDir(), "awg0.conf"))
	if err != nil || dual == nil {
		t.Fatal("dual leased startup")
	}
	defer dual.close()
	if dual.devices == nil || dual.devices.Adapter() != dual.adapter || len(dual.profiles) != 2 || dual.profiles[bindingA.String()] != profileA.String() || dual.profiles[bindingB.String()] != profileB.String() {
		t.Fatal("dual scope changed")
	}
}
