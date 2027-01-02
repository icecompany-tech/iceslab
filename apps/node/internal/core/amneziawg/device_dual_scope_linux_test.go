//go:build linux

package amneziawg

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDualManagedLeaseScope(t *testing.T) {
	if !deviceLinkAbsent("awg0") || !deviceLinkAbsent(V3Interface) {
		t.Skip("requires both AWG names to be unused")
	}

	const (
		binding0 = "aaaaaaaa-0000-4000-8000-000000000001"
		binding3 = "aaaaaaaa-0000-4000-8000-000000000002"
		profile0 = "aaaaaaaa-0000-4000-8000-000000000003"
		profile3 = "aaaaaaaa-0000-4000-8000-000000000004"
		foreign  = "aaaaaaaa-0000-4000-8000-000000000005"
		owner    = "aaaaaaaa-0000-4000-8000-000000000006"
	)
	profiles := map[string]string{binding0: profile0, binding3: profile3}
	digest := strings.Repeat("a", 64)
	dir := t.TempDir()
	logger := slog.New(slog.DiscardHandler)
	units := map[string]int{}
	cfg := Config{
		ConfigPath: filepath.Join(dir, "awg0.conf"), Inbound: InboundConfig{Interface: "awg0"},
		MultiDevice: true, AwgBin: "synthetic-awg", AwgQuickBin: "synthetic-awg-quick", SystemctlBin: "synthetic-systemctl",
		runCmd: func(_ context.Context, bin string, args ...string) ([]byte, error) {
			if bin != "synthetic-systemctl" || len(args) != 3 || args[0] != "show" ||
				args[1] != "--property=LoadState,StandardOutput,StandardError" ||
				(args[2] != "awg-quick@awg0.service" && args[2] != "awg-quick@awg3.service") {
				t.Fatal("unexpected command in the synthetic startup fixture")
			}
			units[args[2]]++
			return []byte("LoadState=loaded\nStandardOutput=null\nStandardError=null\n"), nil
		},
	}

	a := New(cfg, logger)
	if err := a.EnableDualManagedDeviceLeases(binding0, binding0, digest); err == nil || a.deviceLaunch != nil || a.v3.deviceLaunch != nil {
		t.Fatal("duplicate binding accepted or partially assigned")
	}
	a.v3.inboundUnconfirmed = true
	if err := a.EnableDualManagedDeviceLeases(binding0, binding3, digest); err == nil || a.deviceLaunch != nil || a.v3.deviceLaunch != nil {
		t.Fatal("invalid second slot accepted or left a partial first assignment")
	}
	a.v3.inboundUnconfirmed = false

	checkAssignments := func(a *Adapter) {
		t.Helper()
		first, second := a.deviceLaunch, a.v3.deviceLaunch
		if first == nil || second == nil || first == second ||
			first.iface != "awg0" || first.binding != binding0 || first.digest != digest || !first.prepared ||
			second.iface != V3Interface || second.binding != binding3 || second.digest != digest || !second.prepared {
			t.Fatal("startup did not prepare distinct, exact slot assignments")
		}
	}
	prepare := func(a *Adapter) {
		t.Helper()
		if a.EnableDualManagedDeviceLeases(binding0, binding3, digest) != nil || a.PrepareDeviceStartup(profiles) != nil {
			t.Fatal("exact dual managed lease scope refused")
		}
		checkAssignments(a)
	}
	prepare(a)
	if units["awg-quick@awg0.service"] != 1 || units["awg-quick@awg3.service"] != 1 {
		t.Fatal("startup did not verify both private units")
	}
	prepare(New(cfg, logger))

	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("could not read synthetic startup journal")
		}
		return raw
	}
	scopePath := filepath.Join(dir, scopeFile)
	initialScope, initial0, initial3 := read(scopePath), read(a.statePath()), read(a.v3.statePath())
	reject := func(name, first, second string, wanted map[string]string) {
		t.Helper()
		node := New(cfg, logger)
		if node.EnableDualManagedDeviceLeases(first, second, digest) == nil && node.PrepareDeviceStartup(wanted) == nil {
			t.Fatalf("changed scope accepted: %s", name)
		}
	}
	reject("swapped interfaces", binding3, binding0, profiles)
	reject("replaced binding", binding0, foreign, map[string]string{binding0: profile0, foreign: profile3})
	reject("swapped profiles", binding0, binding3, map[string]string{binding0: profile3, binding3: profile0})
	reject("reduced profile scope", binding0, binding3, map[string]string{binding0: profile0})
	single := New(cfg, logger)
	if single.EnableManagedDeviceLeases(binding0, "awg0", digest) == nil &&
		single.PrepareDeviceStartup(map[string]string{binding0: profile0}) == nil {
		t.Fatal("dual scope downgraded to one managed slot")
	}
	if New(cfg, logger).PrepareDeviceStartup(profiles) == nil {
		t.Fatal("dual managed scope downgraded to v2 at startup")
	}
	if !bytes.Equal(read(scopePath), initialScope) || !bytes.Equal(read(a.statePath()), initial0) ||
		!bytes.Equal(read(a.v3.statePath()), initial3) {
		t.Fatal("rejected restart changed a durable journal")
	}

	// Model the durable end of retirement of awg3. The configured neighbor
	// and saved journals are real; no interface or driver is started.
	a.cfg.Inbound = validInbound()
	a.cfg.Inbound.Interface = "awg0"
	a.inboundID, a.deviceLeaseBinding = binding0, binding0
	a.multiVersions[owner] = 1
	a.v3.deviceLeaseBinding = binding3
	a.v3.retiredConfigDigest = strings.Repeat("b", 64)
	a.v3.multiBlocked[owner], a.v3.multiVersions[owner] = true, 1
	for _, slot := range a.both() {
		if err := os.WriteFile(slot.statePath()+".lease", []byte(slot.deviceLeaseBinding), 0600); err != nil || slot.saveState() != nil {
			t.Fatal("could not seed durable slot evidence")
		}
	}
	neighbor := read(a.statePath())
	node := New(cfg, logger)
	prepare(node)
	if node.inboundID != binding0 || node.cfg.Inbound.PrivateKey == "" {
		t.Fatal("first slot was unexpectedly retired")
	}
	withdrawal := UserDeviceSet{UserID: owner, Version: 2, Devices: []UserDevice{}}
	timing := DeviceLeaseTiming{Request: [32]byte{2}}
	if err := node.ApplyBindingDeviceLease(t.Context(), binding3, withdrawal, "", timing); err != nil {
		t.Fatal("late withdrawal for retired awg3 refused while awg0 remained configured")
	}
	if node.v3.multiVersions[owner] != withdrawal.Version || node.v3.retiredLeaseRequests[owner] != timing.Request ||
		!bytes.Equal(read(node.statePath()), neighbor) {
		t.Fatal("withdrawal updated the wrong slot or did not persist its receipt")
	}
	node = New(cfg, logger)
	prepare(node)
	if err := node.ApplyBindingDeviceLease(t.Context(), binding3, withdrawal, "", timing); err != nil {
		t.Fatal("exact late withdrawal replay refused after reopening the journals")
	}
	changed := timing
	changed.Request = [32]byte{3}
	if err := node.ApplyBindingDeviceLease(t.Context(), binding3, withdrawal, "", changed); err == nil {
		t.Fatal("different request got the retired slot's receipt")
	}
	if !bytes.Equal(read(node.statePath()), neighbor) || !deviceLinkAbsent(V3Interface) {
		t.Fatal("late receipt changed the neighboring journal or recreated awg3")
	}
}
