package amneziawg

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Delay the actual commit, independently of the adapter's preflight.
// A lost reply can be followed by failure of the ordinary replacement path.
type delayedFence struct {
	recordingDeviceFence
	now                                      func() time.Time
	delay                                    func()
	opened, lose, failed, isolated, failDeny bool
}

func (g *delayedFence) Replace(ctx context.Context, name string, entries []DeviceFenceLease) error {
	return g.commit(ctx, name, entries, time.Time{})
}

func (g *delayedFence) Renew(ctx context.Context, name string, entries []DeviceFenceLease, deadline time.Time) error {
	return g.commit(ctx, name, entries, deadline)
}

func (g *delayedFence) commit(ctx context.Context, name string, entries []DeviceFenceLease, deadline time.Time) error {
	if g.failed {
		return errors.New("replacement unavailable")
	}
	if g.delay != nil && len(entries) > 0 {
		g.delay()
		g.delay = nil
	}
	if !deadline.IsZero() && !g.now().Before(deadline) {
		return errors.New("commit too late")
	}
	if err := g.recordingDeviceFence.Replace(ctx, name, entries); err != nil {
		return err
	}
	if len(entries) > 0 {
		g.opened = true
		if g.lose {
			g.failed = true
			return errors.New("lost commit result")
		}
	}
	return nil
}

func (g *delayedFence) DenyAll(ctx context.Context, name string) error {
	if g.failDeny {
		return errors.New("filter unavailable")
	}
	g.isolated = true
	return g.recordingDeviceFence.Replace(ctx, name, []DeviceFenceLease{})
}

func TestDeviceLeaseLifecycle(t *testing.T) {
	ctx := t.Context()
	for _, action := range []string{"restart", "stop", "retire", "account", "mutate", "invalid replacement", "late renewal", "lost close", "lost receipt", "rollback", "emergency stop", "dirty receipt"} {
		t.Run(action, func(t *testing.T) {
			cfg := Config{MultiDevice: true, Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf")}
			const binding = "pinned"
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			a := New(cfg, logger)
			if err := a.ApplyInbound(51820, inboundJSON(t, binding, 1, nil)); err != nil {
				t.Fatal(err)
			}
			digest, err := a.BindingDigestForBinding(binding)
			if err != nil {
				t.Fatal(err)
			}
			priorState, err := os.ReadFile(a.statePath())
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			gate := &delayedFence{now: func() time.Time { return now }}
			if err := a.EnrollDeviceFence(ctx, binding, gate); err != nil {
				t.Fatal(err)
			}
			alice := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}
			a.deviceLeases.now = gate.now
			apply := func(prev, end int64) error {
				return a.ApplyBindingDeviceLease(ctx, binding, alice, digest, DeviceLeaseTiming{Previous: prev, Expires: end, Request: [32]byte{1}})
			}
			end := now.Unix() + 80
			if err := apply(0, end); err != nil {
				t.Fatal(err)
			}
			switch action {
			case "rollback":
				if err := os.WriteFile(a.statePath(), priorState, 0600); err != nil {
					t.Fatal(err)
				}
				a = New(cfg, logger)
				alice.Version++
				if a.ApplyBindingDeviceSnapshotWithDigest(binding, alice, digest) == nil || a.Start(ctx) == nil || a.EnrollDeviceFence(ctx, binding, gate) == nil {
					t.Fatal("older journal silently undid enrollment")
				}
				return
			case "emergency stop":
				gate.lose, gate.failDeny = true, true
				active, stops, probes := true, 0, 0
				oldProbe := peerInterfaceAbsent
				defer func() { peerInterfaceAbsent = oldProbe }()
				peerInterfaceAbsent = func(name string) bool { probes++; return name == "awg0" && !active }
				a.cfg.AwgQuickBin = "synthetic-only"
				a.cfg.runCmd = func(_ context.Context, bin string, args ...string) ([]byte, error) {
					if bin != "synthetic-only" || len(args) != 2 || args[0] != "down" || args[1] != "awg0" {
						t.Fatal("unexpected command")
					}
					stops++
					active = false
					return nil, nil
				}
				if apply(end, end+30) == nil || stops != 1 || probes == 0 || active || a.deviceLeases.ready {
					t.Fatal("unrecoverable fence error did not shut down and verify owned interface")
				}
				return
			case "dirty receipt":
				if err := apply(end, end+30); err != nil {
					t.Fatal(err)
				}
				journalWrites := 0
				a.cfg.writeStateFile = func(string, []byte, os.FileMode) error { journalWrites++; return errors.New("write failed") }
				bob := UserDeviceSet{UserID: "bob", Version: 1, Devices: []UserDevice{{DeviceID: "pc", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43"}}}
				if a.ApplyBindingDeviceLease(ctx, binding, bob, digest, DeviceLeaseTiming{Expires: end + 20, Request: [32]byte{2}}) == nil || journalWrites != 1 || !a.multiStateDirty {
					t.Fatal("neighbor state write failure not exercised")
				}
				now = now.Add(81 * time.Second)
				writes := gate.writes
				if err := apply(end, end+30); err != nil || journalWrites != 1 || gate.writes != writes || !a.multiStateDirty {
					t.Fatal("receipt replay attempted to repair a different owner")
				}
				return
			case "late renewal":
				gate.opened = false
				gate.delay = func() { now = now.Add(81 * time.Second) }
				if apply(end, end+30) == nil || gate.opened || gate.delay != nil {
					t.Fatal("renewal installed after previous cutoff")
				}
				return
			case "lost close":
				gate.lose = true
				alice.Version++
				if apply(0, end+10) == nil || !gate.isolated || len(gate.entries) != 0 {
					t.Fatal("lost reply and failed cleanup left a grant")
				}
				gate.failed, gate.lose = false, false
				alice.Version++
				if apply(0, end+20) == nil || len(gate.entries) != 0 {
					t.Fatal("new issue before explicit recovery")
				}
				return
			case "lost receipt":
				if err := apply(end, end+30); err != nil {
					t.Fatal(err)
				}
				now = now.Add(81 * time.Second)
				writes := gate.writes
				if a.ApplyBindingDeviceLease(ctx, binding, alice, digest, DeviceLeaseTiming{Previous: end, Expires: end + 30, Request: [32]byte{2}, ReceiptOnly: true}) == nil || gate.writes != writes {
					t.Fatal("receipt returned for different bytes")
				}
				if err := apply(end, end+30); err != nil || gate.writes != writes {
					t.Fatal("lost receipt must allow readback without a write")
				}
				if apply(end, end+31) == nil || gate.writes != writes {
					t.Fatal("changed request after predecessor expired")
				}
				return
			case "restart":
				a = New(cfg, logger)
				alice.Version++
				if a.ApplyBindingDeviceSnapshotWithDigest(binding, alice, digest) == nil || a.Start(ctx) == nil {
					t.Fatal("restart silently downgraded a protected binding")
				}
				if err := a.EnrollDeviceFence(ctx, binding, gate); err != nil {
					t.Fatal(err)
				}
				if err := a.Start(ctx); err != nil {
					t.Fatal(err)
				}
			case "stop":
				if err := a.Stop(ctx); err != nil {
					t.Fatal(err)
				}
				alice.Version++
				if apply(0, end) == nil {
					t.Fatal("stopped instance still authorizes peers")
				}
			case "retire":
				if err := a.Idle(ctx); err != nil {
					t.Fatal(err)
				}
			case "account":
				if err := a.RemoveUser(alice.UserID); err != nil {
					t.Fatal(err)
				}
			case "mutate":
				if a.ApplyInbound(51999, inboundJSON(t, binding, 1, nil)) == nil {
					t.Fatal("replaced an exclusively owned interface")
				}
				if err := a.ApplyInbound(51820, inboundJSON(t, binding, 1, nil)); err != nil {
					t.Fatal("unchanged binding must remain idempotent")
				}
				if len(gate.entries) != 1 {
					t.Fatal("idempotent update lost access")
				}
				return
			case "invalid replacement":
				alice.Version++
				alice.Devices[0].AllowedIP = "10.77.77.1"
				if apply(0, end) == nil || len(gate.entries) != 1 {
					t.Fatal("invalid next roster changed current grant")
				}
				return
			}
			if len(gate.entries) != 0 {
				t.Fatal("device fence remains open after retirement or withdrawal")
			}
		})
	}
}
