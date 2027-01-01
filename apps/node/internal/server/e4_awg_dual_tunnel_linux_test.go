//go:build linux

package server

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

// Record deadlines only after the kernel accepted the exact same update.
type dualTunnelFence struct {
	amneziawg.DeviceFence
	record *dualLeaseFence
}

func realDualFence(t *testing.T, record *dualLeaseFence) amneziawg.DeviceFence {
	t.Helper()
	gate, err := amneziawg.NewNFTDeviceFence(t.Context(), record.iface, os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256"))
	if err != nil {
		t.Fatal("open dual tunnel fence")
	}
	t.Cleanup(func() {
		if gate.Close() != nil {
			t.Error("close dual tunnel fence")
		}
	})
	return dualTunnelFence{gate, record}
}

func (f dualTunnelFence) Replace(ctx context.Context, name string, leases []amneziawg.DeviceFenceLease) error {
	if err := f.DeviceFence.Replace(ctx, name, leases); err != nil {
		return err
	}
	return f.record.Replace(ctx, name, leases)
}

func (f dualTunnelFence) Renew(ctx context.Context, name string, leases []amneziawg.DeviceFenceLease, deadline time.Time) error {
	if err := f.DeviceFence.Renew(ctx, name, leases, deadline); err != nil {
		return err
	}
	return f.record.Replace(ctx, name, leases)
}

func (f dualTunnelFence) DenyAll(ctx context.Context, name string) error {
	if err := f.DeviceFence.DenyAll(ctx, name); err != nil {
		return err
	}
	return f.record.DenyAll(ctx, name)
}
