//go:build linux

package amneziawg

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Only the CLI is simulated. Both links, independent packet filters and
// outbound UDP checks live in the disposable proof namespace.
func TestNFTDualManagedDeviceLaunch(t *testing.T)   { checkDualLaunch(t, "retire") }
func TestNFTDualManagedDeviceShutdown(t *testing.T) { checkDualLaunch(t, "loss") }

func TestNFTDualManagedDevicePending(t *testing.T) { checkDualLaunch(t, "pending") }
func TestNFTDualManagedDeviceOverlap(t *testing.T) { checkDualLaunch(t, "overlap") }

func TestNFTDualManagedDeviceHookFailure(t *testing.T) { checkDualLaunch(t, "hook") }

func checkDualLaunch(t *testing.T, mode string) {
	requireNFTProofNamespace(t)
	ctx := t.Context()
	sha := os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256")
	cfg := Config{MultiDevice: true, Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf"), AwgBin: "awg", AwgQuickBin: "quick", SystemctlBin: "systemctl"}
	prefixes := map[string]string{"awg0": "10.66.66.", V3Interface: "10.67.67."}
	probe := func(name string, allow bool) {
		t.Helper()
		c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(prefixes[name] + "42"), Port: 37001})
		if err != nil {
			t.Fatal("missing UDP route")
		}
		defer func() { _ = c.Close() }()
		if _, err = c.Write([]byte("dual")); allow && err != nil || !allow && !errors.Is(err, syscall.EPERM) {
			t.Fatalf("wrong UDP policy on %s allow=%t", name, allow)
		}
	}
	failHook := false
	cfg.runCmd = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		switch {
		case bin == "systemctl" && args[0] == "show":
			return []byte("LoadState=loaded\nStandardOutput=null\nStandardError=null\n"), nil
		case bin == "iptables":
			if failHook {
				return nil, errors.New("synthetic PostDown failure")
			}
			if len(args) == len(legacyMasqueradeDelete("awg0")) {
				return nil, errors.New("no legacy rules")
			}
			return nil, nil
		case bin == "quick" && args[0] == "strip" || bin == "awg" && args[0] == "syncconf":
			return []byte("synthetic"), nil
		case bin == "quick" && len(args) == 2 && args[0] == "up" && prefixes[args[1]] != "":
			name := args[1]
			for _, op := range [][]string{{"link", "add", name, "type", "dummy"}, {"addr", "add", prefixes[name] + "1/24", "dev", name}, {"link", "set", name, "up"}} {
				if exec.CommandContext(ctx, "/usr/sbin/ip", op...).Run() != nil {
					t.Fatal("create isolated test interface")
				}
			}
			probe(name, false)
			if mode == "pending" && name == V3Interface {
				return nil, errors.New("synthetic failure after creating link")
			}
			return nil, nil
		default:
			t.Fatal("unexpected command")
		}
		return nil, nil
	}
	a := New(cfg, slog.New(slog.DiscardHandler))
	if a.EnableDualManagedDeviceLeases("one", "three", sha) != nil || a.PrepareDeviceStartup(map[string]string{"one": "p1", "three": "p3"}) != nil || a.Start(ctx) != nil {
		t.Fatal("dual startup")
	}
	if a.ApplyInbound(51820, inboundJSON(t, "three", 1, fixtureWire(t))) == nil || a.ApplyInbound(51821, inboundJSON(t, "one", 3, fixtureWire(t))) == nil {
		t.Fatal("crossed binding")
	}
	if mode == "hook" {
		if a.ApplyInbound(51821, inboundJSON(t, "three", 3, fixtureWire(t))) != nil {
			t.Fatal("initial second slot")
		}
		failHook = true
		if a.RetainInbounds([]string{"one"}) == nil || a.v3.inUse() || deviceLinkAbsent(V3Interface) || !a.v3.deviceLaunch.lost {
			t.Fatal("missing interrupted retirement")
		}
		failHook = false
		probe(V3Interface, false)
		overlap := bytes.Replace(inboundJSON(t, "one", 1, fixtureWire(t)), []byte("10.66.66.0/24"), []byte("10.67.67.0/24"), 1)
		if a.ApplyInbound(51820, overlap) == nil || !deviceLinkAbsent("awg0") {
			t.Error("unconfirmed link allowed overlapping launch")
		}
		if a.Stop(ctx) == nil || a.Stop(ctx) == nil || deviceLinkAbsent(V3Interface) {
			t.Error("ignored loss of ownership on stop")
		}
		return
	}
	if a.ApplyInbound(51820, inboundJSON(t, "one", 1, fixtureWire(t))) != nil {
		t.Fatal("apply first slot")
	}
	raw3 := inboundJSON(t, "three", 3, fixtureWire(t))
	if mode == "overlap" {
		conflict := bytes.Replace(raw3, []byte("10.67.67.0/24"), []byte("10.66.66.0/25"), 1)
		if bytes.Equal(conflict, raw3) || a.ApplyInbound(51821, conflict) == nil || !deviceLinkAbsent(V3Interface) {
			t.Fatal("overlapping subnet allowed")
		}
		if a.ApplyInbound(51820, raw3) == nil || !deviceLinkAbsent(V3Interface) {
			t.Fatal("shared listener allowed")
		}
	}
	err3 := a.ApplyInbound(51821, raw3)
	if mode == "pending" {
		if err3 == nil || deviceLinkAbsent(V3Interface) || a.v3.pendingBinding != "three" {
			t.Fatal("missing pending link")
		}
		probe(V3Interface, false)
		if a.RetainInbounds([]string{"one"}) == nil {
			t.Fatal("acknowledged unconfirmed retirement")
		}
		if deviceLinkAbsent(V3Interface) || deviceLinkAbsent("awg0") {
			t.Fatal("forgotten link or lost neighbor")
		}
		if a.Stop(ctx) == nil || !deviceLinkAbsent("awg0") {
			t.Fatal("stop lost pending link error")
		}
		return
	}
	if err3 != nil {
		t.Fatal("apply two slots")
	}
	probe("awg0", false)
	probe(V3Interface, false)
	grant := func(id, key, iface string, mark byte) string {
		t.Helper()
		digest, err := a.BindingDigestForBinding(id)
		set := UserDeviceSet{UserID: "owner", Version: 1, Devices: []UserDevice{{DeviceID: id, PublicKey: key, AllowedIP: prefixes[iface] + "42"}}}
		if err != nil || a.ApplyBindingDeviceLease(ctx, id, set, digest, DeviceLeaseTiming{Expires: time.Now().Unix() + 60, Request: [32]byte{mark}}) != nil {
			t.Fatal("isolated grant")
		}
		return digest
	}
	one := grant("one", testWGPubKeyA, "awg0", 1)
	probe("awg0", true)
	probe(V3Interface, false)
	three := grant("three", testWGPubKeyB, V3Interface, 2)
	probe("awg0", true)
	probe(V3Interface, true)
	// A pending operation on awg0 must not stall validation on awg3.
	a.restartMu.Lock()
	done := make(chan error, 1)
	go func() { done <- a.CheckBindingDeviceLease(ctx, "three", three) }()
	select {
	case err := <-done:
		a.restartMu.Unlock()
		if err != nil {
			t.Fatal("neighbor readiness")
		}
	case <-time.After(3 * time.Second):
		a.restartMu.Unlock()
		<-done
		t.Fatal("independent generation blocked")
	}
	if mode == "loss" {
		if exec.CommandContext(ctx, "/usr/sbin/ip", "link", "del", "awg0").Run() != nil {
			t.Fatal("remove first test link")
		}
		if a.CheckBindingDeviceLease(ctx, "one", one) == nil || a.CheckBindingDeviceLease(ctx, "three", three) != nil {
			t.Fatal("wrong failure scope")
		}
		probe(V3Interface, true)
		if a.Stop(ctx) == nil || !deviceLinkAbsent(V3Interface) {
			t.Fatal("shutdown abandoned healthy sibling after loss of first link")
		}
		return
	}
	if a.RetainInbounds([]string{"one"}) != nil || !deviceLinkAbsent(V3Interface) || a.CheckBindingDeviceLease(ctx, "three", three) == nil {
		t.Fatal("retire second slot")
	}
	ack := func(mark byte) error {
		return a.ApplyBindingDeviceLease(ctx, "three", UserDeviceSet{UserID: "owner", Version: 2, Devices: []UserDevice{}}, "", DeviceLeaseTiming{Request: [32]byte{mark}})
	}
	if ack(3) != nil || ack(3) != nil || ack(4) == nil || a.CheckBindingDeviceLease(ctx, "one", one) != nil {
		t.Fatal("late withdrawal isolation")
	}
	probe("awg0", true)
	if a.Stop(ctx) != nil || !deviceLinkAbsent("awg0") || !deviceLinkAbsent(V3Interface) {
		t.Fatal("shutdown")
	}
}
