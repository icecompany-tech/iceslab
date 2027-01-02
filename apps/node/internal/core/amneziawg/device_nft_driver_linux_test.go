//go:build linux

package amneziawg

import (
	"context"
	"testing"
	"time"
)

func TestNFTDeviceFenceRejectsUnowned(t *testing.T) {
	var driver NFTDeviceFence
	leases := []DeviceFenceLease{}
	previous := time.Unix(1_800_000_000, 0).UTC()

	call := func(ctx context.Context, method string) error {
		switch method {
		case "replace":
			return driver.Replace(ctx, "awg0", leases)
		case "renew":
			return driver.Renew(ctx, "awg0", leases, previous)
		case "check":
			return driver.Check(ctx, "awg0", leases)
		case "deny-all":
			return driver.DenyAll(ctx, "awg0")
		default:
			t.Fatalf("unknown NFT device fence method %q", method)
			return nil
		}
	}

	for _, method := range []string{"replace", "renew", "check", "deny-all"} {
		if err := call(context.Background(), method); err == nil {
			t.Fatalf("uninitialized NFT device fence accepted %s", method)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, method := range []string{"replace", "renew", "check", "deny-all"} {
		if err := call(ctx, method); err == nil {
			t.Fatalf("canceled context accepted by %s", method)
		}
	}
}
