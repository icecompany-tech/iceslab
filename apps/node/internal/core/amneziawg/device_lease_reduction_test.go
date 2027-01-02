package amneziawg

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type reductionDeviceFence struct {
	recordingDeviceFence
	replacements [][]DeviceFenceLease
	loseReply    bool
}

func (f *reductionDeviceFence) Replace(ctx context.Context, iface string, peers []DeviceFenceLease) error {
	f.replacements = append(f.replacements, slices.Clone(peers))
	if err := f.recordingDeviceFence.Replace(ctx, iface, peers); err != nil {
		return err
	}
	if f.loseReply {
		f.loseReply = false
		return errors.New("synthetic lost replacement reply")
	}
	return nil
}

func TestDeviceLeaseReductionKeepsExactDeadline(t *testing.T) {
	for _, scenario := range []string{"success", "lost fence reply", "failed journal", "extension refused", "changed address"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			cfg := Config{MultiDevice: true, Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf")}
			psk, fingerprint := devicePSKFixture(13)
			cfg.DevicePSK = func(publicKey string) (string, error) {
				if publicKey == testWGPubKeyB {
					return psk, nil
				}
				return "", nil
			}
			a := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			const binding = "binding-reduction"
			if err := a.ApplyInbound(51820, inboundJSON(t, binding, 1, nil)); err != nil {
				t.Fatalf("configure synthetic binding: %v", err)
			}
			digest, err := a.BindingDigestForBinding(binding)
			if err != nil {
				t.Fatal("confirm synthetic binding")
			}
			fence := new(reductionDeviceFence)
			if err := a.EnrollDeviceFence(ctx, binding, fence); err != nil {
				t.Fatal("enroll synthetic device fence")
			}
			now := time.Now()
			a.deviceLeases.now = func() time.Time { return now }
			end := now.Unix() + 60
			first := UserDevice{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42"}
			kept := UserDevice{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43", PSKSHA256: fingerprint}
			neighbor := UserDevice{DeviceID: "pc", PublicKey: testWGPubKeyC, AllowedIP: "10.66.66.44"}
			apply := func(owner string, revision uint64, devices []UserDevice, deadline int64, request byte) error {
				return a.ApplyBindingDeviceLease(ctx, binding, UserDeviceSet{UserID: owner, Version: revision, Devices: devices},
					digest, DeviceLeaseTiming{Expires: deadline, Request: [32]byte{request}})
			}
			if apply("alice", 1, []UserDevice{first, kept}, end, 1) != nil ||
				apply("bob", 1, []UserDevice{neighbor}, end+20, 2) != nil {
				t.Fatal("initial grants failed")
			}
			original := slices.Clone(fence.entries)
			if len(original) != 3 {
				t.Fatal("initial gate has the wrong roster")
			}
			wantReduced := original[1:]
			wantNeighbor := original[2:]
			if wantReduced[0].IP != netip.MustParseAddr(kept.AllowedIP) || wantNeighbor[0].IP != netip.MustParseAddr(neighbor.AllowedIP) {
				t.Fatal("initial gate has the wrong addresses")
			}
			fence.replacements = nil
			now = now.Add(time.Second)
			deadline := end
			switch scenario {
			case "lost fence reply":
				fence.loseReply = true
			case "failed journal":
				a.cfg.writeStateFile = func(string, []byte, os.FileMode) error { return errors.New("synthetic journal failure") }
			case "extension refused":
				deadline++
			case "changed address":
				kept.AllowedIP = "10.66.66.45"
			}
			err = apply("alice", 2, []UserDevice{kept}, deadline, 3)
			if scenario == "changed address" {
				if err != nil || len(fence.replacements) != 2 || !slices.Equal(fence.replacements[0], wantNeighbor) ||
					len(fence.entries) != 2 || fence.entries[0] != wantNeighbor[0] ||
					fence.entries[1].IP != netip.MustParseAddr(kept.AllowedIP) || fence.entries[1].Until.Unix() != end {
					t.Fatal("changed peer bypassed close-before-replace")
				}
				return
			}
			if scenario == "extension refused" {
				if err == nil || len(fence.replacements) != 0 || !slices.Equal(fence.entries, original) {
					t.Fatal("a pure reduction extended or modified its active lease")
				}
				return
			}
			if len(fence.replacements) == 0 || !slices.Equal(fence.replacements[0], wantReduced) {
				t.Fatal("first fence update did not remove only the withdrawn peer with exact survivor deadlines")
			}
			if scenario == "success" {
				if err != nil {
					t.Fatal("authorized reduction failed")
				}
				for _, stage := range fence.replacements {
					if !slices.Equal(stage, wantReduced) {
						t.Fatal("an intermediate fence interrupted or extended a survivor")
					}
				}
				writes := len(fence.replacements)
				if apply("alice", 2, []UserDevice{kept}, end, 3) != nil || len(fence.replacements) != writes {
					t.Fatal("exact replay was not read-only")
				}
				if apply("alice", 1, []UserDevice{first, kept}, end, 1) == nil || len(fence.replacements) != writes {
					t.Fatal("obsolete roster replay changed the gate")
				}
				return
			}
			if err == nil || !slices.Equal(fence.entries, wantNeighbor) {
				t.Fatal("unconfirmed reduction did not close its owner and preserve the neighbor")
			}
			for _, stage := range fence.replacements[1:] {
				if !slices.Equal(stage, wantNeighbor) {
					t.Fatal("cleanup reopened a peer or changed the neighbor deadline")
				}
			}
		})
	}
}
