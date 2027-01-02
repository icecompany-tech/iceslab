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
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func newMultiDeviceTestAdapter(t *testing.T, cfgPath string) *Adapter {
	t.Helper()
	return New(Config{
		Inbound:     validInbound(),
		ConfigPath:  cfgPath,
		MultiDevice: true,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestSyncUserDevicesConfigOnlyIsAtomicAndBillsOneUser(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "awg0.conf")
	a := newMultiDeviceTestAdapter(t, cfgPath)
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{
		{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"},
		{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43/32"},
	}}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatal(err)
	}
	if len(a.multiPeers["alice"]) != 2 {
		t.Fatalf("multi peers=%d, want 2", len(a.multiPeers["alice"]))
	}
	blob, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if count := countPeerBlocks(string(blob)); count != 2 {
		t.Fatalf("rendered peer blocks=%d, want 2", count)
	}
	stats, err := a.GetStats()
	if err != nil || len(stats.Users) != 1 || stats.Users[0].UserID != "alice" {
		t.Fatalf("stats rows=%d err=%v, want one alice row", len(stats.Users), err)
	}

	conflict := UserDeviceSet{UserID: "bob", Version: 1, Devices: []UserDevice{{DeviceID: "other", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.44"}}}
	if err := a.SyncUserDevices(conflict); !errors.Is(err, ErrMultiDeviceConflict) {
		t.Fatalf("collision error=%v", err)
	}
	if _, ok := a.multiPeers["bob"]; ok {
		t.Fatal("collision changed state")
	}
	if err := a.SyncUserDevices(UserDeviceSet{UserID: "alice", Version: 3, Devices: set.Devices}); !errors.Is(err, ErrMultiDeviceVersion) {
		t.Fatalf("version gap error=%v", err)
	}
	duplicate := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{
		{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"},
		{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"},
	}}
	if err := a.SyncUserDevices(duplicate); !errors.Is(err, ErrMultiDeviceVersion) {
		t.Fatalf("non-bijective same-version replay error=%v", err)
	}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatalf("idempotent repeat: %v", err)
	}
	a.mu.Lock()
	a.inboundID = "bound"
	a.mu.Unlock()
	legacyErr := a.SetUserAccess(core.User{
		UserID: "alice", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.44",
	}, []string{"bound"}, false)
	if !errors.Is(legacyErr, ErrMultiDeviceConflict) {
		t.Fatalf("legacy multi-device resurrection error=%v", legacyErr)
	}
	if _, ok := a.peers["alice"]; ok {
		t.Fatal("legacy SetUserAccess resurrected a multi-device user")
	}
	if err := a.ApplyBindingDeviceSnapshot("bound", UserDeviceSet{UserID: "nul\x00user", Version: 1}); !errors.Is(err, ErrMultiDeviceInvalid) {
		t.Fatalf("NUL user id error=%v", err)
	}
	if err := a.ApplyBindingDeviceSnapshot("bound", UserDeviceSet{UserID: "carol", Version: 1, Devices: []UserDevice{{
		DeviceID: "nul\x00device", PublicKey: testWGPubKeyC, AllowedIP: "10.66.66.44",
	}}}); !errors.Is(err, ErrMultiDeviceInvalid) {
		t.Fatalf("NUL device id error=%v", err)
	}
	if err := a.ApplyBindingDeviceSnapshot("bound", UserDeviceSet{UserID: "dave", Version: 1, Devices: []UserDevice{{
		DeviceID: "interface", PublicKey: testWGPubKeyC, AllowedIP: "10.66.66.1",
	}}}); !errors.Is(err, ErrMultiDeviceInvalid) {
		t.Fatalf("interface address error=%v", err)
	}
}

func TestSyncUserDevicesRevokeVersionsRestartAndStateWriteRetry(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "awg0.conf")
	failed := false
	a := newMultiDeviceTestAdapter(t, cfgPath)
	a.cfg.writeStateFile = func(path string, body []byte, mode os.FileMode) error {
		if failed {
			return errors.New("synthetic state write failure")
		}
		return os.WriteFile(path, body, mode)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	failed = true
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{
		{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"},
		{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43"},
	}}
	if err := a.SyncUserDevices(set); err == nil {
		t.Fatal("expected state write failure")
	}
	failed = false
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatalf("retry after state write failure: %v", err)
	}
	if err := a.RevokeUserDevice("alice", "phone", 1); !errors.Is(err, ErrMultiDeviceVersion) {
		t.Fatalf("stale revoke error=%v", err)
	}
	failed = true
	if err := a.RevokeUserDevice("alice", "phone", 2); err == nil {
		t.Fatal("expected state write failure for revoke")
	}
	failed = false
	if err := a.RevokeUserDevice("alice", "phone", 2); err != nil {
		t.Fatalf("retry revoke: %v", err)
	}
	if len(a.multiPeers["alice"]) != 1 {
		t.Fatalf("after one revoke peers=%d", len(a.multiPeers["alice"]))
	}
	if err := a.RevokeUserDevices("alice", 3); err != nil {
		t.Fatalf("revoke all: %v", err)
	}
	if len(a.multiPeers["alice"]) != 0 || a.multiVersions["alice"] != 3 {
		t.Fatalf("after all revoke peers=%v version=%d", a.multiPeers["alice"], a.multiVersions["alice"])
	}
	if err := a.SyncUserDevices(set); !errors.Is(err, ErrMultiDeviceVersion) {
		t.Fatalf("stale set after revoke error=%v", err)
	}

	restarted := newMultiDeviceTestAdapter(t, cfgPath)
	if len(restarted.multiPeers["alice"]) != 0 || restarted.multiVersions["alice"] != 3 {
		t.Fatalf("restart state peers=%v version=%d", restarted.multiPeers["alice"], restarted.multiVersions["alice"])
	}
	if err := restarted.SyncUserDevices(UserDeviceSet{UserID: "alice", Version: 4, Devices: []UserDevice{{DeviceID: "tablet", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.44"}}}); err != nil {
		t.Fatalf("new version after revoke: %v", err)
	}
}

func TestRemoveUserRetainsMultiDeviceTombstoneAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "awg0.conf")
	a := newMultiDeviceTestAdapter(t, cfgPath)
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{
		DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42",
	}}}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveUser("alice"); err != nil {
		t.Fatalf("RemoveUser: %v", err)
	}
	restarted := newMultiDeviceTestAdapter(t, cfgPath)
	if err := restarted.SyncUserDevices(set); !errors.Is(err, ErrMultiDeviceVersion) {
		t.Fatalf("replayed removed set error=%v", err)
	}
	legacy := coreUserForMultiTest("alice", testWGPubKeyA, "10.66.66.42")
	if err := restarted.AddUser(legacy); !errors.Is(err, ErrMultiDeviceConflict) {
		t.Fatalf("legacy replay error=%v", err)
	}
}

func TestLegacyWithdrawalRemovesMultiPeersAndStaysWithdrawn(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "awg0.conf")
	a := newMultiDeviceTestAdapter(t, cfgPath)
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{
		DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42",
	}}}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.inboundID = "bound"
	a.mu.Unlock()
	user := core.User{UserID: "alice", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.42"}
	if err := a.SetUserAccess(user, nil, false); err != nil {
		t.Fatalf("withdrawal: %v", err)
	}
	if len(a.multiPeers["alice"]) != 0 || a.multiVersions["alice"] != 1 {
		t.Fatal("withdrawal removed the tombstone or retained a live peer")
	}
	if !a.UserAccessMatches(user, nil) {
		t.Fatal("confirmed withdrawal did not match before restart")
	}
	restarted := newMultiDeviceTestAdapter(t, cfgPath)
	if !restarted.UserAccessMatches(user, nil) {
		t.Fatal("confirmed withdrawal did not match after restart")
	}
}

func TestApplyUserDeviceSnapshotAcceptsMonotonicRevisionGaps(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "awg0.conf")
	a := newMultiDeviceTestAdapter(t, cfgPath)
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	v3 := UserDeviceSet{UserID: "alice", Version: 3, Devices: []UserDevice{{
		DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42",
	}}}
	if err := a.ApplyUserDeviceSnapshot(v3); err != nil {
		t.Fatalf("initial v3 snapshot: %v", err)
	}
	if err := a.ApplyUserDeviceSnapshot(UserDeviceSet{UserID: "alice", Version: 2, Devices: v3.Devices}); !errors.Is(err, ErrMultiDeviceVersion) {
		t.Fatalf("stale v2 snapshot error=%v", err)
	}
	if err := a.ApplyUserDeviceSnapshot(v3); err != nil {
		t.Fatalf("exact v3 replay: %v", err)
	}
	restarted := newMultiDeviceTestAdapter(t, cfgPath)
	v4 := UserDeviceSet{UserID: "alice", Version: 4, Devices: []UserDevice{{
		DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43",
	}}}
	if err := restarted.ApplyUserDeviceSnapshot(v4); err != nil {
		t.Fatalf("v3 to v4 after restart: %v", err)
	}
	if err := restarted.ApplyUserDeviceSnapshot(UserDeviceSet{UserID: "alice", Version: 2, Devices: v3.Devices}); !errors.Is(err, ErrMultiDeviceVersion) {
		t.Fatalf("late v2 after v4 error=%v", err)
	}
	if err := restarted.ApplyUserDeviceSnapshot(UserDeviceSet{UserID: "bob", Version: 7}); err != nil {
		t.Fatalf("initial v7 empty snapshot: %v", err)
	}
}

func TestSyncUserDevicesReloadFailureRestoresPreviousConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "awg0.conf")
	a := newMultiDeviceTestAdapter(t, cfgPath)
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{
		DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42",
	}}}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatal(err)
	}
	a.cfg.AwgBin = "fixture-awg"
	a.cfg.AwgQuickBin = "fixture-quick"
	a.cfg.runCmd = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("synthetic reload failure")
	}
	next := UserDeviceSet{UserID: "alice", Version: 2, Devices: []UserDevice{{
		DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42",
	}, {
		DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43",
	}}}
	if err := a.SyncUserDevices(next); err == nil {
		t.Fatal("reload failure returned nil")
	}
	if a.multiVersions["alice"] != 1 || len(a.multiPeers["alice"]) != 1 {
		t.Fatal("failed reload changed the in-memory multi-device state")
	}
	blob, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if count := countPeerBlocks(string(blob)); count != 1 {
		t.Fatalf("failed reload left %d peer blocks, want 1", count)
	}
	if !a.inboundUnconfirmed {
		t.Fatal("failed reload did not block false acknowledgement")
	}
}

func coreUserForMultiTest(userID, publicKey, allowedIP string) core.User {
	return core.User{UserID: userID, AmneziaWGPublicKey: publicKey, AmneziaWGAllowedIP: allowedIP}
}

func countPeerBlocks(config string) int {
	return strings.Count(config, "[Peer]\n") + strings.Count(config, "[Peer]\r\n")
}

func TestDeviceAccessFence(t *testing.T) {
	initial := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}
	for _, action := range []string{"remove", "deny before first", "retire"} {
		t.Run(action, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "awg0.conf")
			a := newMultiDeviceTestAdapter(t, path)
			if err := a.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if action != "deny before first" {
				if err := a.SyncUserDevices(initial); err != nil {
					t.Fatal(err)
				}
			}
			switch action {
			case "remove":
				if err := a.RemoveUser("alice"); err != nil {
					t.Fatal(err)
				}
			case "deny before first":
				if err := a.SetUserAccess(core.User{UserID: "alice"}, nil, false); err != nil {
					t.Fatal(err)
				}
			case "retire":
				if err := a.idleOne(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			restarted := newMultiDeviceTestAdapter(t, path)
			if err := restarted.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if action == "retire" {
				if err := restarted.reconcileRetiredPeer("alice", false); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("retired config reappeared")
				}
			}
			for _, version := range []uint64{1, 2, 5} {
				set := initial
				set.Version = version
				if err := restarted.ApplyUserDeviceSnapshot(set); !errors.Is(err, ErrMultiDeviceVersion) {
					t.Fatalf("withdrawn user accepted version %d: %v", version, err)
				}
			}
			if len(restarted.multiPeers["alice"]) != 0 {
				t.Fatal("withdrawn peer reappeared")
			}
		})
	}
}

func TestDeviceRemoveRetriesAfterSyncFailure(t *testing.T) {
	a := newMultiDeviceTestAdapter(t, filepath.Join(t.TempDir(), "awg0.conf"))
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatal(err)
	}
	a.cfg.AwgBin = "fixture-awg"
	a.cfg.AwgQuickBin = "fixture-quick"
	calls := 0
	a.cfg.runCmd = func(context.Context, string, ...string) ([]byte, error) {
		calls++
		return nil, errors.New("synthetic reload failure")
	}
	for attempt := range 2 {
		if attempt == 1 {
			// The disk roster is already empty, but the failed sync is not confirmed.
			cfg := a.cfg
			a = New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if !a.removalPending["alice"] {
				t.Fatal("lost pending removal on restart")
			}
		}
		before := calls
		if a.RemoveUser("alice") == nil || calls == before {
			t.Fatal("removal acknowledged without successful sync")
		}
	}
	a.cfg.AwgBin = ""
	a.cfg.AwgQuickBin = ""
	if err := a.RemoveUser("alice"); err != nil {
		t.Fatal(err)
	}
	if a.removalPending["alice"] {
		t.Fatal("successful retry remained pending")
	}
}

func TestDeviceRevokeCannotAdoptAnotherPendingSnapshot(t *testing.T) {
	a := newMultiDeviceTestAdapter(t, filepath.Join(t.TempDir(), "awg0.conf"))
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatal(err)
	}
	set.Version++
	entered, release := make(chan struct{}), make(chan struct{})
	a.cfg.writeStateFile = func(string, []byte, os.FileMode) error {
		close(entered)
		<-release
		return errors.New("synthetic pending write")
	}
	writeResult, removeResult := make(chan error, 1), make(chan error, 1)
	go func() { writeResult <- a.SyncUserDevices(set) }()
	select {
	case <-entered:
	case err := <-writeResult:
		t.Fatalf("write did not reach state persistence: %v", err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("state writer timed out")
	}
	go func() { removeResult <- a.RevokeUserDevice("alice", "phone", 2) }()
	close(release)
	if <-writeResult == nil {
		t.Fatal("pending write accepted")
	}
	if !errors.Is(<-removeResult, ErrMultiDeviceVersion) {
		t.Fatal("stale revoke accepted")
	}
	a.cfg.writeStateFile = nil
	if !errors.Is(a.RevokeUserDevice("alice", "phone", 2), ErrMultiDeviceVersion) {
		t.Fatal("revoke retried another operation")
	}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatal(err)
	}
	if len(a.multiPeers["alice"]) != 1 {
		t.Fatal("pending peer changed")
	}
}

func TestDeviceWithdrawalBeforeFirstBinding(t *testing.T) {
	cfg := Config{MultiDevice: true, Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf")}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := New(cfg, logger)
	user := core.User{UserID: "never-issued"}
	if err := a.SetUserAccess(user, nil, false); err != nil {
		t.Fatal(err)
	}
	a = New(cfg, logger)
	if !a.UserAccessMatches(user, nil) {
		t.Fatal("inactive withdrawal lost on restart")
	}
	if err := a.ApplyInbound(51820, inboundJSON(t, "b1", 1, nil)); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyBindingDeviceSnapshot("b1", UserDeviceSet{UserID: user.UserID, Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}); !errors.Is(err, ErrMultiDeviceVersion) {
		t.Fatal("first snapshot bypassed an earlier withdrawal")
	}
}
