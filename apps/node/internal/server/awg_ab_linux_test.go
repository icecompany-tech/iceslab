//go:build linux

package server

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

// One interface, two independent owner deadlines. Re-read the applied kernel
// policy and the actual server config before allowing each traffic probe.
func checkABDeviceDelivery(t *testing.T, d personalBridgeDir, read func() string, key string, requests *e4AWGLeaseRequests, gate *dualLeaseFence, live amneziawg.DeviceFence, cfg Config, channel *abEntryHTTP) {
	t.Helper()
	ips := []string{"10.66.66.2", "10.66.66.3"}
	var initial string
	resume, crash, checkClosed := exerciseABPauseFence(t, d, cfg, channel, false, func() {
		conf := read()
		checkE4AWGDualConfig(t, conf, key, "10.66.66.1/24", 51820, nil, "ab-pause", ips)
		if initial != "" && initial != conf {
			t.Fatal("changed AWG config during route pause")
		}
		initial = conf
		gate.mu.Lock()
		leases := append([]amneziawg.DeviceFenceLease{}, gate.leases...)
		gate.mu.Unlock()
		if len(leases) != 2 || live.Check(t.Context(), "awg0", leases) != nil {
			t.Fatal("lost device during route pause")
		}
	})
	resume()
	for _, step := range []struct {
		name    string
		applied uint64
		start   int
	}{
		{"ab-active", 2, 0}, {"ab-refused", 2, 0}, {"ab-awg-off", 3, 1}, {"ab-private-off", 3, 1}, {"ab-clean", 4, 2},
	} {
		d.wait(t, step.name, 45*time.Second)
		requests.check(t, step.name, step.applied)
		conf := read()
		checkE4AWGDualConfig(t, conf, key, "10.66.66.1/24", 51820, nil, step.name, ips[step.start:])
		gate.mu.Lock()
		leases := append([]amneziawg.DeviceFenceLease{}, gate.leases...)
		gate.mu.Unlock()
		if len(leases) != len(ips)-step.start || live.Check(t.Context(), "awg0", leases) != nil {
			t.Fatal("wrong live A/B device fence")
		}
		for i, ip := range ips {
			var until int64
			for _, l := range leases {
				if l.IP.String() == ip {
					if until != 0 || !l.Until.After(time.Now()) {
						t.Fatal("invalid A/B lease")
					}
					until = l.Until.Unix()
				}
			}
			if (i >= step.start) != (until != 0) {
				t.Fatal("wrong A/B owner deadline")
			}
			if until != 0 {
				public, ok := e4AWGPublicKeyForIP(conf, ip)
				if !ok {
					t.Fatal("missing A/B peer")
				}
				digest := sha256.Sum256([]byte(public))
				awgBridgeWrite(t, string(d), step.name+"-"+ip, hex.EncodeToString(digest[:]))
			}
			awgBridgeWrite(t, string(d), step.name+"-"+ip+".until", strconv.FormatInt(until, 10))
		}
		d.signal(t, step.name+".configured")
		d.wait(t, step.name+".probed", 25*time.Second)
		d.signal(t, step.name+".checked")
		if step.name == "ab-refused" {
			crash(nil)
		}
	}
	d.wait(t, "lease-finish", 25*time.Second)
	requests.check(t, "lease-finish", 4)
	checkClosed()
}
