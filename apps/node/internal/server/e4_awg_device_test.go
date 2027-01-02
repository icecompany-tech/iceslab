//go:build linux

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

// The legacy AddUser request represents a single peer per user. A key
// change through that API must still replace the old peer.
func TestE4AWGTwoDevicesOneUserDocumentsTheCurrentBoundary(t *testing.T) {
	adapter, readConfig := e4AWGDeviceFixture(t, false)
	deviceOne := core.User{UserID: "user-with-two-devices", AmneziaWGPublicKey: "BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AmneziaWGAllowedIP: "10.66.66.2"}
	deviceTwo := core.User{UserID: deviceOne.UserID, AmneziaWGPublicKey: "CAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AmneziaWGAllowedIP: "10.66.66.3"}
	otherUser := core.User{UserID: "independent-user", AmneziaWGPublicKey: "DAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AmneziaWGAllowedIP: "10.66.66.4"}
	if err := adapter.AddUser(deviceOne); err != nil {
		t.Fatalf("register first synthetic device: %v", err)
	}
	if got := readConfig(); !strings.Contains(got, "PublicKey = "+deviceOne.AmneziaWGPublicKey) || !strings.Contains(got, "AllowedIPs = 10.66.66.2/32") {
		t.Fatal("first device was not registered")
	}
	if err := adapter.AddUser(otherUser); err != nil {
		t.Fatalf("register independent user: %v", err)
	}
	if got := readConfig(); strings.Count(got, "[Peer]") != 2 || !strings.Contains(got, "PublicKey = "+otherUser.AmneziaWGPublicKey) || !strings.Contains(got, "AllowedIPs = 10.66.66.4/32") {
		t.Fatal("independent user did not coexist with the first device")
	}
	if err := adapter.AddUser(deviceTwo); err != nil {
		t.Fatalf("register second synthetic device: %v", err)
	}
	got := readConfig()
	if strings.Count(got, "[Peer]") != 2 || !strings.Contains(got, "PublicKey = "+deviceTwo.AmneziaWGPublicKey) || !strings.Contains(got, "AllowedIPs = 10.66.66.3/32") {
		t.Fatal("second device did not replace the first user's peer")
	}
	if strings.Contains(got, "PublicKey = "+deviceOne.AmneziaWGPublicKey) || strings.Contains(got, "AllowedIPs = 10.66.66.2/32") {
		t.Fatal("adapter falsely retained two peers for one user")
	}
	if !strings.Contains(got, "PublicKey = "+otherUser.AmneziaWGPublicKey) || !strings.Contains(got, "AllowedIPs = 10.66.66.4/32") {
		t.Fatal("independent user's peer was lost during replacement")
	}
	if err := adapter.RemoveUser(deviceOne.UserID); err != nil {
		t.Fatalf("revoke user: %v", err)
	}
	if got := readConfig(); strings.Count(got, "[Peer]") != 1 || strings.Contains(got, deviceTwo.AmneziaWGPublicKey) || !strings.Contains(got, "PublicKey = "+otherUser.AmneziaWGPublicKey) || !strings.Contains(got, "AllowedIPs = 10.66.66.4/32") {
		t.Fatal("revoke removed the wrong peer or left the revoked peer active")
	}
}

func e4AWGDeviceFixture(t *testing.T, multi bool) (*amneziawg.Adapter, func() string) {
	t.Helper()
	return startE4DeviceAdapter(t, filepath.Join(t.TempDir(), "awg0.conf"), multi)
}

func e4DeviceConfig(configPath string, multi bool) amneziawg.Config {
	return amneziawg.Config{
		Inbound: amneziawg.InboundConfig{
			Interface:  "awg0",
			PrivateKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			Address:    "10.66.66.1/24",
			Jc:         4, Jmin: 40, Jmax: 70,
			S1: 72, S2: 56, S3: 32, S4: 16,
			H1: 100, H2: 200, H3: 300, H4: 400,
		},
		ConfigPath: configPath, MultiDevice: multi,
	}
}

func startE4DeviceAdapter(t *testing.T, configPath string, multi bool) (*amneziawg.Adapter, func() string) {
	t.Helper()
	adapter := amneziawg.New(e4DeviceConfig(configPath, multi), slog.New(slog.NewTextHandler(io.Discard, nil)))
	return adapter, startE4ConfiguredAdapter(t, adapter, configPath)
}

func startE4ConfiguredAdapter(t *testing.T, adapter *amneziawg.Adapter, configPath string) func() string {
	t.Helper()
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("start synthetic AWG adapter: %v", err)
	}
	readConfig := func() string {
		t.Helper()
		blob, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatalf("read synthetic AWG config: %v", err)
		}
		return string(blob)
	}
	return readConfig
}

// Verify the final peer blocks produced by the adapter, including the
// association between each key and its own address. No kernel device is used.
func TestE4AWGIndependentDeviceRevocation(t *testing.T) {
	adapter, read := e4AWGDeviceFixture(t, true)
	const user = "fbc50d45-5751-4816-a574-04da81c54109"
	a := amneziawg.UserDevice{DeviceID: "8e861b45-2cb3-4b45-9fd7-11dcb6c60b7d", PublicKey: "BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AllowedIP: "10.66.66.2"}
	b := amneziawg.UserDevice{DeviceID: "ecd56c3d-8798-4510-91c8-a8c12f39f1ee", PublicKey: "CAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AllowedIP: "10.66.66.3"}
	other := amneziawg.UserDevice{DeviceID: "eb40c682-269b-4839-aa50-a3c6d54d21e8", PublicKey: "DAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AllowedIP: "10.66.66.4"}
	if err := adapter.AddUser(core.User{UserID: "independent-user", AmneziaWGPublicKey: other.PublicKey, AmneziaWGAllowedIP: other.AllowedIP}); err != nil {
		t.Fatal("legacy user setup failed")
	}
	assertPeers := e4PeerCheck(t, read)
	sync := func(version uint64, devices ...amneziawg.UserDevice) error {
		return adapter.SyncUserDevices(amneziawg.UserDeviceSet{UserID: user, Version: version, Devices: devices})
	}
	if sync(1, a) != nil || sync(2, a, b) != nil {
		t.Fatal("failed to enroll independent devices")
	}
	assertPeers(a, b, other)
	if err := adapter.RevokeUserDevice(user, a.DeviceID, 3); err != nil {
		t.Fatal("single device revocation failed")
	}
	assertPeers(b, other)
	if sync(2, a, b) == nil || sync(3, a, b) == nil {
		t.Fatal("accepted an obsolete or conflicting snapshot")
	}
	assertPeers(b, other)
	if err := adapter.RevokeUserDevices(user, 4); err != nil {
		t.Fatal("account revocation failed")
	}
	if sync(3, b) == nil {
		t.Fatal("accepted a snapshot predating revocation")
	}
	assertPeers(other)
}

func e4PeerCheck(t *testing.T, read func() string) func(...amneziawg.UserDevice) {
	t.Helper()
	return func(want ...amneziawg.UserDevice) {
		t.Helper()
		blocks := strings.Split(read(), "[Peer]")[1:]
		if len(blocks) != len(want) {
			t.Fatalf("got %d peer blocks, expected %d", len(blocks), len(want))
		}
		for _, device := range want {
			matches := 0
			for _, block := range blocks {
				if strings.Contains(block, "PublicKey = "+device.PublicKey) && strings.Contains(block, "AllowedIPs = "+device.AllowedIP+"/32") {
					matches++
				}
			}
			if matches != 1 {
				t.Fatal("expected one matching key and address in the same peer block")
			}
		}
	}

}

// This is a synthetic, test-only handoff from TestAWGDevicesPostgres.
// It deliberately exercises the production adapter without enabling a
// network endpoint, provisioning a real interface, or accepting private keys.
func TestE4AWGDeviceSnapshots(t *testing.T) {
	path := os.Getenv("ICESLAB_E4_AWG_SNAPSHOT_FILE")
	if path == "" {
		t.Skip("requires the isolated AWG device rehearsal")
	}
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 16384 {
		t.Fatal("invalid AWG rehearsal file")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal("cannot open AWG rehearsal file")
	}
	defer func() { _ = file.Close() }()
	current, err := file.Stat()
	if err != nil || !os.SameFile(current, info) {
		t.Fatal("AWG rehearsal file changed")
	}
	var history []struct {
		UserID    string                 `json:"userId"`
		ProfileID string                 `json:"profileId"`
		Version   uint64                 `json:"version"`
		Devices   []amneziawg.UserDevice `json:"devices"`
	}
	decoder := json.NewDecoder(io.LimitReader(file, 16385))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&history) != nil || decoder.Decode(new(any)) != io.EOF || len(history) != 4 {
		t.Fatal("expected exactly four PostgreSQL snapshots")
	}
	owner, profile := history[0].UserID, history[0].ProfileID
	for _, id := range []string{owner, profile} {
		if v, err := uuid.Parse(id); err != nil || v == uuid.Nil || v.String() != id {
			t.Fatal("invalid snapshot identity")
		}
	}
	configPath := filepath.Join(t.TempDir(), "awg0.conf")
	adapter, read := startE4DeviceAdapter(t, configPath, true)
	assertPeers := e4PeerCheck(t, read)
	var previous amneziawg.UserDeviceSet
	for i, count := range []int{1, 2, 1, 0} {
		row := history[i]
		if row.UserID != owner || row.ProfileID != profile || row.Version != uint64(i+1) || row.Devices == nil || len(row.Devices) != count {
			t.Fatalf("unexpected snapshot at step %d", i+1)
		}
		set := amneziawg.UserDeviceSet{UserID: owner, Version: row.Version, Devices: row.Devices}
		for range 2 {
			if adapter.SyncUserDevices(set) != nil {
				t.Fatalf("failed to apply snapshot %d", row.Version)
			}
			assertPeers(row.Devices...)
		}
		// Start a fresh adapter from persisted state before testing a stale replay.
		if err := adapter.Stop(t.Context()); err != nil {
			t.Fatal("stop config-only adapter")
		}
		adapter, read = startE4DeviceAdapter(t, configPath, true)
		assertPeers = e4PeerCheck(t, read)
		assertPeers(row.Devices...)
		if i != 0 && !errors.Is(adapter.SyncUserDevices(previous), amneziawg.ErrMultiDeviceVersion) {
			t.Fatal("stale snapshot did not fail with a version conflict")
		}
		assertPeers(row.Devices...)
		previous = set
	}
	a, b := history[0].Devices[0], history[2].Devices[0]
	both := history[1].Devices
	samePair := both[0] == a && both[1] == b || both[0] == b && both[1] == a
	if !samePair || a.DeviceID == b.DeviceID || a.PublicKey == b.PublicKey || a.AllowedIP == b.AllowedIP {
		t.Fatal("revoke did not preserve the sibling peer")
	}

	// The panel reads the current full set, not a stream of mutations.
	// A polling agent may see only 1 -> 3, or connect at 2 and then see 4.
	for _, start := range []int{0, 1} {
		configPath := filepath.Join(t.TempDir(), "awg0.conf")
		startAgent := func() (*amneziawg.Adapter, func(...amneziawg.UserDevice)) {
			node, read := startE4DeviceAdapter(t, configPath, true)
			return node, e4PeerCheck(t, read)
		}
		frame := func(i int) amneziawg.UserDeviceSet {
			row := history[i]
			return amneziawg.UserDeviceSet{UserID: owner, Version: row.Version, Devices: row.Devices}
		}
		node, check := startAgent()
		for _, i := range []int{start, start + 2} {
			if node.ApplyUserDeviceSnapshot(frame(i)) != nil {
				t.Fatalf("full snapshot %d failed", i+1)
			}
			check(history[i].Devices...)
			if node.Stop(t.Context()) != nil {
				t.Fatal("stop snapshot adapter")
			}
			node, check = startAgent()
			check(history[i].Devices...)
		}
		if !errors.Is(node.ApplyUserDeviceSnapshot(frame(start+1)), amneziawg.ErrMultiDeviceVersion) {
			t.Fatal("late intermediate snapshot accepted after restart")
		}
		check(history[start+2].Devices...)
	}
}

// The regular user reconcile path must withdraw every device even if
// this user has never had a legacy single-peer entry on the interface.
func TestE4AWGAccessWithdrawal(t *testing.T) {
	const user = "fbc50d45-5751-4816-a574-04da81c54109"
	a := amneziawg.UserDevice{DeviceID: "8e861b45-2cb3-4b45-9fd7-11dcb6c60b7d", PublicKey: "BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AllowedIP: "10.66.66.2"}
	b := amneziawg.UserDevice{DeviceID: "ecd56c3d-8798-4510-91c8-a8c12f39f1ee", PublicKey: "CAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AllowedIP: "10.66.66.3"}
	other := amneziawg.UserDevice{DeviceID: "eb40c682-269b-4839-aa50-a3c6d54d21e8", PublicKey: "DAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AllowedIP: "10.66.66.4"}

	configPath := filepath.Join(t.TempDir(), "awg0.conf")
	adapter, read := startE4DeviceAdapter(t, configPath, true)
	principal := core.User{UserID: user}
	one := amneziawg.UserDeviceSet{UserID: user, Version: 1, Devices: []amneziawg.UserDevice{a, b}}
	two := amneziawg.UserDeviceSet{UserID: "743b367a-a166-450f-aa4e-a58c58361c9f", Version: 1, Devices: []amneziawg.UserDevice{other}}
	if adapter.SyncUserDevices(one) != nil || adapter.SyncUserDevices(two) != nil {
		t.Fatal("device setup failed")
	}
	check := e4PeerCheck(t, read)
	check(a, b, other)
	if adapter.UserAccessMatches(principal, nil) {
		t.Fatal("read-only denial check ignored active devices")
	}
	check(a, b, other)
	if err := adapter.SetUserAccess(principal, nil, false); err != nil {
		t.Fatal("account withdrawal failed")
	}
	check(other)
	if err := adapter.Stop(t.Context()); err != nil {
		t.Fatal("stop config-only adapter")
	}
	adapter, read = startE4DeviceAdapter(t, configPath, true)
	check = e4PeerCheck(t, read)
	check(other)
	if adapter.SyncUserDevices(one) == nil {
		t.Fatal("replayed a revoked device set after restart")
	}
	if !adapter.UserAccessMatches(principal, nil) {
		t.Fatal("confirmed withdrawal lost on restart")
	}
	one.Version = 2
	if adapter.ApplyUserDeviceSnapshot(one) == nil {
		t.Fatal("delayed snapshot reopened withdrawn access")
	}
	check(other)
}
