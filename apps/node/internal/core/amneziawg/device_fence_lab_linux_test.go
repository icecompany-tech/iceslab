//go:build linux

package amneziawg

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"
)

// The isolated runner checks all network namespaces and owns nft. This
// process only renders a synthetic plan and exits before packet probes.
func TestAWGDeviceFenceLab(t *testing.T) {
	if os.Getenv("ICESLAB_AWG_FENCE_LAB") != "1" {
		t.Skip("isolated AWG device fence lab only")
	}
	for _, kind := range []string{"net", "user"} {
		prior := os.Getenv("parent_" + kind)
		cur, err := os.Readlink("/proc/thread-self/ns/" + kind)
		if prior == "" || err != nil || cur == prior {
			t.Fatal("namespace boundary missing")
		}
	}
	iface, err := net.InterfaceByName("awg0")
	if err != nil || iface.Index <= 0 {
		t.Fatal("isolated peer link unavailable")
	}
	now := time.Now()
	first := now.Add(9 * time.Second).Truncate(time.Second)
	neighbor := now.Add(90 * time.Second).Truncate(time.Second)
	batch, err := deviceFenceBatch(iface.Name, iface.Index, now, []deviceFenceLease{
		{IP: netip.MustParseAddr("10.77.0.11"), Until: first},
		{IP: netip.MustParseAddr("10.77.0.12"), Until: neighbor},
	})
	if err != nil || len(batch) == 0 || !bytes.Contains(batch, []byte(first.UTC().Format("2006-01-02 15:04:05"))) {
		t.Fatal("missing absolute expiry")
	}
	fmt.Printf("FENCE %d %d %s\n", first.Unix(), neighbor.Unix(), base64.StdEncoding.EncodeToString(batch))
}

func TestAWGDeviceFenceNoReplayWindow(t *testing.T) {
	now := time.Date(2026, 12, 30, 1, 0, 0, 200_000_000, time.FixedZone("east", 3*3600))
	lease := deviceFenceLease{IP: netip.MustParseAddr("10.77.0.11"), Until: now.Add(11 * time.Second)}
	for _, step := range []struct {
		elapsed time.Duration
		timeout string
	}{{0, "10800ms"}, {5 * time.Second, "5800ms"}} {
		rules, err := deviceFenceBatch("awg3", 41, now.Add(step.elapsed), []deviceFenceLease{lease})
		if err != nil || !bytes.Contains(rules, []byte("timeout "+step.timeout)) ||
			bytes.Count(rules, []byte(`meta time < "2026-12-29 22:00:11"`)) != 2 {
			t.Fatal("both directions must retain the original UTC cutoff and shrink the timeout")
		}
	}
	if rules, err := deviceFenceBatch("awg3", 41, lease.Until.Truncate(time.Second), []deviceFenceLease{lease}); err == nil || len(rules) != 0 {
		t.Fatal("replay at cutoff was accepted")
	}
}
