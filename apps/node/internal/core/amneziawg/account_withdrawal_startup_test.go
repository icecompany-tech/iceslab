package amneziawg

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestAWGStartupReconcilesPendingAccountWithdrawal(t *testing.T) {
	previous := interfaceExists
	interfaceExists = func(string) bool { return true }
	t.Cleanup(func() { interfaceExists = previous })
	for _, gen := range []struct {
		iface, subnetPrefix string
		protocol            int
	}{{"awg0", "10.66.66.", 1}, {V3Interface, "10.67.67.", 3}} {
		t.Run(gen.iface, func(t *testing.T) {
			const binding = "synthetic-awg-binding"
			dir := t.TempDir()
			logger := slog.New(slog.DiscardHandler)
			cfg := Config{Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(dir, "awg0.conf"), MultiDevice: true}
			a := New(cfg, logger)
			if err := a.ApplyInbound(51820, inboundJSON(t, binding, gen.protocol, fixtureWire(t))); err != nil {
				t.Fatal("configure the synthetic binding")
			}
			owner := UserDeviceSet{UserID: "alice", Version: 5, Devices: []UserDevice{
				{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: gen.subnetPrefix + "42"},
				{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: gen.subnetPrefix + "43"},
			}}
			neighbor := UserDeviceSet{UserID: "neighbor", Version: 1, Devices: []UserDevice{{
				DeviceID: "phone", PublicKey: testWGPubKeyC, AllowedIP: gen.subnetPrefix + "44",
			}}}
			for _, set := range []UserDeviceSet{owner, neighbor} {
				if err := a.ApplyBindingDeviceSnapshot(binding, set); err != nil {
					t.Fatal("configure synthetic device roster")
				}
			}
			selected := func(a *Adapter) *Adapter {
				if gen.protocol == 3 {
					return a.v3
				}
				return a
			}
			confPath := filepath.Join(dir, gen.iface+".conf")
			statePath := peerStatePath(confPath)
			read := func(path string) []byte {
				t.Helper()
				blob, err := os.ReadFile(path)
				if err != nil {
					t.Fatal("read the synthetic AWG file")
				}
				return blob
			}
			assertState := func(pending bool) {
				t.Helper()
				var st savedState
				if err := json.Unmarshal(read(statePath), &st); err != nil {
					t.Fatal("decode the synthetic AWG state")
				}
				if st.RemovalPending[owner.UserID] != pending || !st.MultiBlocked[owner.UserID] ||
					st.MultiVersions[owner.UserID] != owner.Version || len(st.MultiPeers[owner.UserID]) != 0 ||
					st.MultiVersions[neighbor.UserID] != neighbor.Version || len(st.MultiPeers[neighbor.UserID]) != 1 {
					t.Fatal("unexpected withdrawal fence or neighbor in saved state")
				}
			}
			assertRoster := func(conf string, ownerPresent bool) {
				t.Helper()
				count := 1
				if ownerPresent {
					count += 2
				}
				if countPeerBlocks(conf) != count || strings.Contains(conf, testWGPubKeyA) != ownerPresent ||
					strings.Contains(conf, testWGPubKeyB) != ownerPresent ||
					!strings.Contains(conf, "PublicKey = "+testWGPubKeyC+"\nAllowedIPs = "+gen.subnetPrefix+"44/32\n") {
					t.Fatal("unexpected peer roster on the selected interface")
				}
			}
			live := string(read(confPath))
			var upCalls, syncCalls int
			failSync := true
			cfg.AwgBin, cfg.AwgQuickBin = "synthetic-awg", "synthetic-quick"
			cfg.runCmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name + " " + args[0] {
				case "synthetic-quick up":
					if args[1] != gen.iface {
						t.Fatal("startup touched the other AWG generation")
					}
					upCalls++
					return []byte("already exists"), errors.New("synthetic live interface")
				case "synthetic-quick strip":
					return read(confPath), nil
				case "synthetic-awg syncconf":
					if args[1] != gen.iface {
						t.Fatal("syncconf touched the other AWG generation")
					}
					syncCalls++
					assertState(true)
					next := string(read(args[2]))
					assertRoster(next, false)
					if failSync {
						return nil, errors.New("synthetic kernel apply failure")
					}
					live = next
					return nil, nil
				case "iptables -t":
					return nil, errors.New("synthetic legacy rule absent")
				default:
					t.Fatal("unexpected command or interface bounce")
					return nil, nil
				}
			}
			a = New(cfg, logger)
			if err := selected(a).removeOne(owner.UserID); err == nil || syncCalls != 1 {
				t.Fatal("initial withdrawal did not stop after saving the fence")
			}
			assertRoster(live, true)
			assertState(true)
			a = New(cfg, logger)
			if err := a.Start(t.Context()); err == nil || upCalls != 1 || syncCalls != 2 || selected(a).started {
				t.Fatal("startup accepted an account withdrawal without a successful sync")
			}
			if _, err := selected(a).reconcilePeer(core.User{UserID: owner.UserID}, nil, false, true); err == nil {
				t.Fatal("the unfinished withdrawal matched a receipt")
			}
			assertState(true)
			assertRoster(live, true)
			failSync = false
			a = New(cfg, logger)
			if err := a.Start(t.Context()); err != nil || upCalls != 2 || syncCalls != 3 || !selected(a).started {
				t.Fatal("retry did not synchronize the already-running interface")
			}
			assertState(false)
			assertRoster(live, false)
			assertRoster(string(read(confPath)), false)
			a = New(cfg, logger)
			if err := a.Start(t.Context()); err != nil || syncCalls != 3 {
				t.Fatal("confirmed withdrawal was still pending after restart")
			}
			for _, version := range []uint64{owner.Version - 1, owner.Version, owner.Version + 1} {
				owner.Version = version
				if !errors.Is(a.ApplyBindingDeviceSnapshot(binding, owner), ErrMultiDeviceVersion) {
					t.Fatal("a replay reopened the terminal account fence")
				}
			}
			assertRoster(live, false)
		})
	}
}
