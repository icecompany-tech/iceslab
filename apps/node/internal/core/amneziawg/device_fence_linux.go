//go:build linux

package amneziawg

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// A lease covers one already authenticated peer's exact inner address.
// The caller must pin the network namespace, verify that the interface is
// continuously and exclusively owned and use UTC for nft. Name and index
// are not an incarnation ID. Revoke before link teardown or reuse. Do not
// use on offloaded paths which can bypass the netfilter hooks.
type deviceFenceLease = DeviceFenceLease

var errDeviceFence = errors.New("invalid AWG device fence")

// deviceFenceBatch renders a first install, never an update of an unknown
// table. The whole batch must be submitted as one nft transaction. The set
// ages in kernel time even if the agent stops. The per-address wall clock
// cutoff also limits delayed installation and replay of the original batch.
// Round both limits down. An explicit empty roster closes the interface.
func deviceFenceBatch(iface string, ifindex int, now time.Time, leases []deviceFenceLease) ([]byte, error) {
	if (iface != "awg0" && iface != V3Interface) || ifindex < 1 || ifindex > math.MaxInt32 ||
		now.Unix() <= 0 || now.Unix() >= math.MaxInt64/int64(time.Second)-120 ||
		leases == nil || len(leases) > 256 {
		return nil, errDeviceFence
	}
	peers := slices.Clone(leases)
	slices.SortFunc(peers, func(a, b deviceFenceLease) int { return a.IP.Compare(b.IP) })
	name := "iceslab_" + iface + "_devices"
	var b strings.Builder
	fmt.Fprintf(&b, "create table inet %s\n", name)
	fmt.Fprintf(&b, "add set inet %s live { type ipv4_addr; flags timeout; }\n", name)
	for i, peer := range peers {
		remaining := min(peer.Until.UTC().Truncate(time.Second).Sub(now.UTC()), peer.Until.Sub(now)).Milliseconds()
		if !peer.IP.Is4() || !peer.IP.IsPrivate() || i > 0 && peers[i-1].IP == peer.IP ||
			remaining <= 0 || peer.Until.UTC().After(now.UTC().Add(120*time.Second)) {
			return nil, errDeviceFence
		}
		fmt.Fprintf(&b, "add element inet %s live { %s timeout %dms }\n", name, peer.IP, remaining)
	}
	// Before ingress NAT and after egress NAT, including local and forwarded
	// packets in both directions. No conntrack state can bypass the guard.
	for _, side := range []struct {
		hook, index, address string
		priority             int
	}{{"prerouting", "iif", "saddr", -310}, {"postrouting", "oif", "daddr", 210}} {
		chain := name + " guard_" + side.index
		fmt.Fprintf(&b, "add chain inet %s { type filter hook %s priority %d; policy accept; }\n", chain, side.hook, side.priority)
		// Reject a renamed link as well as a new link reusing the name.
		fmt.Fprintf(&b, "add rule inet %s meta %s %d meta %sname != %q counter drop\n", chain, side.index, ifindex, side.index, iface)
		for _, peer := range peers {
			fmt.Fprintf(&b, "add rule inet %s meta %sname %q meta %s %d ip %s %s ip %s @live meta time < %q counter return\n",
				chain, side.index, iface, side.index, ifindex, side.address, peer.IP, side.address, peer.Until.UTC().Format("2006-01-02 15:04:05"))
		}
		fmt.Fprintf(&b, "add rule inet %s meta %sname %q counter drop\n", chain, side.index, iface)
	}
	return []byte(b.String()), nil
}
