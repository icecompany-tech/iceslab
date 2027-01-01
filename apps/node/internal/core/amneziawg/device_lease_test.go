package amneziawg

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

type recordingDeviceFence struct {
	entries []DeviceFenceLease
	writes  int
	after   func()
	refused bool
}

func (r *recordingDeviceFence) Replace(_ context.Context, iface string, entries []DeviceFenceLease) error {
	if iface != "awg0" || entries == nil {
		return errors.New("bad fence scope")
	}
	r.entries = slices.Clone(entries)
	r.writes++
	if f := r.after; f != nil && len(entries) > 0 {
		r.after = nil
		f()
	}
	if r.refused && len(entries) > 0 {
		return errors.New("lost replacement acknowledgement")
	}
	return nil
}

func (r *recordingDeviceFence) Renew(ctx context.Context, name string, entries []DeviceFenceLease, deadline time.Time) error {
	if deadline.IsZero() {
		return errors.New("no renewal deadline")
	}
	return r.Replace(ctx, name, entries)
}
func (r *recordingDeviceFence) DenyAll(ctx context.Context, name string) error {
	return r.Replace(ctx, name, []DeviceFenceLease{})
}

func (r *recordingDeviceFence) Check(_ context.Context, iface string, entries []DeviceFenceLease) error {
	if iface != "awg0" || !slices.Equal(r.entries, entries) {
		return errors.New("unknown device lease")
	}
	return nil
}

func TestDeviceLeaseRejectsExpiredReplayAndDowngrade(t *testing.T) {
	ctx := t.Context()
	cfg := Config{MultiDevice: true, Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf")}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	const binding = "binding-1"
	a := New(cfg, logger)
	if err := a.ApplyInbound(51820, inboundJSON(t, binding, 1, nil)); err != nil {
		t.Fatal(err)
	}
	digest, err := a.BindingDigestForBinding(binding)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_900_000_000, 0)
	gate := new(recordingDeviceFence)
	enroll := func() {
		t.Helper()
		if err := a.EnrollDeviceFence(ctx, binding, gate); err != nil {
			t.Fatal(err)
		}
		a.deviceLeases.now = func() time.Time { return now }
		if gate.entries == nil || len(gate.entries) != 0 {
			t.Fatal("enrollment must close everything")
		}
	}
	alice := UserDeviceSet{UserID: "alice", Version: 5, Devices: []UserDevice{{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}}}
	bob := UserDeviceSet{UserID: "bob", Version: 1, Devices: []UserDevice{{DeviceID: "pc", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43"}}}
	end := now.Unix() + 20
	apply := func(set UserDeviceSet, prev, until int64, ok bool) {
		t.Helper()
		d := digest
		if len(set.Devices) == 0 {
			d = ""
		}
		err := a.ApplyBindingDeviceLease(ctx, binding, set, d, DeviceLeaseTiming{Previous: prev, Expires: until, Request: [32]byte{1}})
		if (err == nil) != ok {
			t.Fatalf("device lease accepted=%t, want %t", err == nil, ok)
		}
	}
	apply(alice, 0, end, false)
	enroll()
	if a.ApplyBindingDeviceSnapshotWithDigest(binding, alice, digest) == nil || a.ApplyBindingDeviceSnapshot(binding, alice) == nil {
		t.Fatal("timeless snapshot on protected binding")
	}
	if a.AddUser(core.User{UserID: "legacy", AmneziaWGPublicKey: testWGPubKeyC, AmneziaWGAllowedIP: "10.66.66.44"}) == nil {
		t.Fatal("legacy add bypass")
	}
	apply(alice, 0, end, true)
	apply(bob, 0, end+70, true)
	if len(gate.entries) != 2 {
		t.Fatal("second grant removed neighbor")
	}
	writes := gate.writes
	apply(alice, 0, end, true)
	apply(alice, 0, end+10, false)
	apply(alice, end-1, end+10, false)
	changed := cloneUserDeviceSet(alice)
	changed.Devices[0].PublicKey = testWGPubKeyC
	apply(changed, end, end+10, false)
	if gate.writes != writes {
		t.Fatal("replay or stale changed the timer")
	}
	apply(alice, end, end+15, true)
	apply(alice, end, end+15, true)
	apply(alice, end, end+35, false)
	now = now.Add(36 * time.Second)
	apply(alice, end, end+15, false)
	apply(alice, end+15, end+45, false)
	apply(alice, 0, end+45, false)
	alice.Version++
	apply(alice, 0, end+45, true)
	alice.Version++
	alice.Devices = []UserDevice{}
	apply(alice, 0, 0, true)
	apply(alice, 0, 0, true)
	if len(gate.entries) != 1 || gate.entries[0].IP.String() != "10.66.66.43" || gate.entries[0].Until.Unix() != end+70 {
		t.Fatal("neighbor changed on withdrawal")
	}
	a = New(cfg, logger)
	enroll()
	apply(bob, 0, end+70, false)
	apply(bob, end+70, end+80, false)
	bob.Version++
	apply(bob, 0, end+80, true)
	if len(gate.entries) != 1 {
		t.Fatal("restart did not fence old credentials")
	}
	// A lost acknowledgement can mean the replacement already took effect.
	// The new owner's interval must be removed before returning an error.
	gate.refused = true
	bob.Version++
	apply(bob, 0, end+90, false)
	if len(gate.entries) != 0 {
		t.Fatal("failed open left a grant")
	}
	gate.refused = false
	bob.Version++
	gate.after = func() { now = now.Add(15 * time.Second) }
	apply(bob, 0, now.Unix()+12, false)
	if len(gate.entries) != 0 {
		t.Fatal("late open confirmed a grant")
	}
}
