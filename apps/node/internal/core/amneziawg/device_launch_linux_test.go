//go:build linux

package amneziawg

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The AWG CLI is synthetic. Both hooks, the tables and the dummy links
// belong to the throwaway namespace established by the proof runner.
func TestNFTManagedDeviceLaunch(t *testing.T)   { checkManagedLaunch(t, "stop") }
func TestNFTManagedDeviceReplaced(t *testing.T) { checkManagedLaunch(t, "replace") }
func TestNFTManagedDeviceRetired(t *testing.T)  { checkManagedLaunch(t, "retire") }

func TestNFTManagedDeviceLostACK(t *testing.T) { checkManagedLaunch(t, "lost-ack") }

func TestNFTManagedDeviceDownRace(t *testing.T) { checkManagedLaunch(t, "down-race") }

func checkManagedLaunch(t *testing.T, mode string) {
	replaced := mode == "replace"
	requireNFTProofNamespace(t)
	ctx := t.Context()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sha := os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256")
	const binding = "binding-1"
	profiles := map[string]string{binding: "profile-1"}
	for _, tc := range []struct {
		name   string
		gen    int
		subnet string
		stored bool
	}{
		{"awg0", 1, "10.66.66.", false}, {V3Interface, 3, "10.67.67.", true},
	} {
		cfg := Config{MultiDevice: true, Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf")}
		wire := inboundJSON(t, binding, tc.gen, fixtureWire(t))
		if tc.stored {
			seed := New(cfg, logger)
			if seed.ApplyInbound(51820, wire) != nil {
				t.Fatal("saved binding fixture")
			}
		}
		ups, downs, hooks := 0, 0, 0
		probe := func(allow bool) {
			t.Helper()
			c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(tc.subnet + "42"), Port: 37001})
			if err != nil {
				t.Fatal("probe unavailable")
			}
			defer func() { _ = c.Close() }()
			_, err = c.Write([]byte("launch"))
			if allow && err != nil || !allow && !errors.Is(err, syscall.EPERM) {
				t.Fatalf("wrong launch policy for %s allow=%t", tc.name, allow)
			}
		}
		cfg.AwgBin, cfg.AwgQuickBin, cfg.SystemctlBin = "awg", "quick", "systemctl"
		cfg.runCmd = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			if bin == "iptables" {
				if len(args) == len(legacyMasqueradeDelete(tc.name)) {
					return nil, errors.New("no legacy rules")
				}
				if replaced || ups != 1 {
					t.Fatal("unowned cleanup")
				}
				hooks++
				if hooks == 3 {
					probe(false)
					downs++
					if mode == "down-race" {
						for _, op := range [][]string{{"link", "del", tc.name}, {"link", "add", tc.name, "type", "dummy"}} {
							if exec.CommandContext(ctx, "/usr/sbin/ip", op...).Run() != nil {
								t.Fatal("teardown race fixture")
							}
						}
					}
				}
				return nil, nil
			}
			if bin == "systemctl" && args[0] == "show" {
				return []byte("LoadState=loaded\nStandardOutput=null\nStandardError=null\n"), nil
			}
			if bin == "quick" && args[0] == "strip" || bin == "awg" && args[0] == "syncconf" {
				return []byte("synthetic"), nil
			}
			if bin != "quick" || len(args) != 2 || args[1] != tc.name {
				t.Fatal("unexpected management command")
			}
			switch args[0] {
			case "up":
				ups++
				for _, a := range [][]string{{"link", "add", tc.name, "type", "dummy"}, {"addr", "add", tc.subnet + "1/24", "dev", tc.name}, {"link", "set", tc.name, "up"}} {
					if exec.CommandContext(ctx, "/usr/sbin/ip", a...).Run() != nil {
						t.Fatal("isolated link")
					}
				}
				probe(false)
			case "down":
				t.Fatal("name-only teardown")
			default:
				t.Fatal("unexpected quick operation")
			}
			return nil, nil
		}
		a := New(cfg, logger)
		if a.EnableManagedDeviceLeases(binding, tc.name, sha) != nil || a.PrepareDeviceStartup(profiles) != nil {
			t.Fatal("device settings")
		}
		if err := a.Start(ctx); err != nil {
			t.Fatal("managed start", err)
		}
		if (ups == 1) != tc.stored {
			t.Fatal("early launch")
		}
		if a.ApplyInbound(51820, inboundJSON(t, "other", tc.gen, fixtureWire(t))) == nil || a.ApplyInbound(51820, inboundJSON(t, binding, 4-tc.gen, fixtureWire(t))) == nil {
			t.Fatal("foreign binding or generation")
		}
		if err := a.ApplyInbound(51820, wire); err != nil {
			t.Fatal("first push", err)
		}
		if a.ApplyInbound(51820, wire) != nil || ups != 1 || downs != 0 {
			t.Fatal("unexpected restart")
		}
		probe(false)
		digest, err := a.BindingDigestForBinding(binding)
		set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: tc.subnet + "42"}}}
		if err != nil || a.ApplyBindingDeviceSnapshotWithDigest(binding, set, digest) == nil {
			t.Fatal("digest or downgrade")
		}
		if mode == "stop" {
			link, err := net.InterfaceByName(tc.name)
			if err != nil || a.CheckBindingDeviceLease(ctx, binding, digest) != nil {
				t.Fatal("ready link refused")
			}
			for _, op := range []string{"down", "up"} {
				if exec.CommandContext(ctx, "/usr/sbin/ip", "link", "set", tc.name, op).Run() != nil {
					t.Fatal("toggle isolated link")
				}
				current, err := net.InterfaceByName(tc.name)
				if err != nil || current.Index != link.Index || (current.Flags&net.FlagUp != 0) != (op == "up") {
					t.Fatal("unexpected link state")
				}
				if (a.CheckBindingDeviceLease(ctx, binding, digest) == nil) != (op == "up") {
					t.Fatalf("lease readiness after link %s", op)
				}
			}
		}
		if err := a.ApplyBindingDeviceLease(ctx, binding, set, digest, DeviceLeaseTiming{Expires: time.Now().Unix() + 30, Request: [32]byte{1}}); err != nil {
			t.Fatal("first lease", err)
		}
		probe(true)
		if mode == "down-race" {
			if a.Stop(ctx) == nil || downs != 1 {
				t.Fatal("teardown race not rejected")
			}
			if _, err := net.InterfaceByName(tc.name); err != nil {
				t.Fatal("replacement deleted")
			}
			if exec.CommandContext(ctx, "/usr/sbin/ip", "link", "del", tc.name).Run() != nil {
				t.Fatal("test cleanup")
			}
			continue
		}
		if replaced {
			for _, args := range [][]string{{"link", "del", tc.name}, {"link", "add", tc.name, "type", "dummy"}} {
				if exec.CommandContext(ctx, "/usr/sbin/ip", args...).Run() != nil {
					t.Fatal("replacement fixture")
				}
			}
			if a.Stop(ctx) == nil || a.Stop(ctx) == nil || a.Idle(ctx) == nil || downs != 0 {
				t.Fatal("stopped unrelated link")
			}
			if _, err := net.InterfaceByName(tc.name); err != nil {
				t.Fatal("replacement lost")
			}
			foreign := New(cfg, logger)
			if foreign.EnableManagedDeviceLeases(binding, tc.name, sha) != nil || foreign.PrepareDeviceStartup(profiles) == nil {
				t.Fatal("accepted existing interface")
			}
			if exec.CommandContext(ctx, "/usr/sbin/ip", "link", "del", tc.name).Run() != nil {
				t.Fatal("foreign fixture cleanup")
			}
			continue
		}
		if mode == "retire" || mode == "lost-ack" {
			ack := func(a *Adapter, rev uint64, key byte) error {
				return a.ApplyBindingDeviceLease(ctx, binding, UserDeviceSet{UserID: set.UserID, Version: rev, Devices: []UserDevice{}}, "", DeviceLeaseTiming{Request: [32]byte{key}})
			}
			if mode == "lost-ack" && ack(a, 2, 2) != nil {
				t.Fatal("active revoke")
			}
			if a.Idle(ctx) != nil || downs != 1 {
				t.Fatal("managed retirement")
			}
			if ack(a, 1, 2) == nil || ack(a, 2, 2) != nil || ack(a, 2, 3) == nil || ack(a, 2, 2) != nil {
				t.Fatal("late empty withdrawal or replay")
			}
			restored := New(cfg, logger)
			if restored.EnableManagedDeviceLeases(binding, tc.name, sha) != nil || restored.PrepareDeviceStartup(profiles) != nil || restored.Start(ctx) != nil {
				t.Fatal("retired restart")
			}
			if ack(restored, 2, 2) != nil || ack(restored, 2, 3) == nil || ack(restored, 1, 1) == nil || ack(restored, 3, 3) != nil || ack(restored, 2, 2) == nil {
				t.Fatal("restart withdrawal or replay")
			}
			if restored.ApplyInbound(51820, wire) == nil || restored.ApplyBindingDeviceLease(ctx, binding, set, digest, DeviceLeaseTiming{Expires: time.Now().Unix() + 30, Request: [32]byte{1}}) == nil || ups != 1 || downs != 1 {
				t.Fatal("retired entry revived")
			}
			if exec.CommandContext(ctx, "/usr/sbin/ip", "link", "add", tc.name, "type", "dummy").Run() != nil {
				t.Fatal("foreign link")
			}
			if ack(restored, 3, 3) == nil || ack(restored, 4, 4) == nil || restored.Idle(ctx) == nil || downs != 1 {
				t.Fatal("unverified withdrawal or down")
			}
			foreign := New(cfg, logger)
			if foreign.EnableManagedDeviceLeases(binding, tc.name, sha) != nil || foreign.PrepareDeviceStartup(profiles) == nil {
				t.Fatal("accepted existing interface")
			}
			if exec.CommandContext(ctx, "/usr/sbin/ip", "link", "del", tc.name).Run() != nil {
				t.Fatal("foreign fixture cleanup")
			}
			continue
		}
		if a.Stop(ctx) != nil || downs != 1 {
			t.Fatal("unconfirmed stop")
		}
		if New(cfg, logger).PrepareDeviceStartup(profiles) == nil {
			t.Fatal("restart without opt-in")
		}
		retry := New(cfg, logger)
		if retry.EnableManagedDeviceLeases(binding, tc.name, sha) != nil || retry.PrepareDeviceStartup(profiles) != nil {
			t.Fatal("restart preparation")
		}
		if retry.Start(ctx) == nil || ups != 1 || retry.Stop(ctx) != nil || downs != 1 {
			t.Fatal("adopted old table or touched foreign link")
		}
	}
}
