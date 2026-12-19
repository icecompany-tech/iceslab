package chain

import (
	"net/netip"
	"testing"
	"time"
)

// This test model stands in for kernel packet evaluation and monotonic time.
// It does not create interfaces, sockets or firewall rules.
type greKernelLeaseModel struct {
	iface        string
	local, peer  netip.Addr
	now, expires time.Duration
	revision     uint64
	withdrawn    bool
}

type greKernelPacket struct {
	iface       string
	from, to    netip.Addr
	inbound     bool
	established bool
}

func (k *greKernelLeaseModel) selectLink(revision uint64, lifetime time.Duration) bool {
	if revision <= k.revision || lifetime <= 0 || lifetime > 30*time.Second || k.withdrawn {
		return false
	}
	k.revision, k.expires = revision, k.now+lifetime
	return true
}

func (k *greKernelLeaseModel) withdraw(revision uint64) bool {
	if revision < k.revision || revision == k.revision && !k.withdrawn {
		return false
	}
	k.revision, k.expires, k.withdrawn = revision, 0, true
	return true
}

func (k greKernelLeaseModel) passes(p greKernelPacket) bool {
	from, to := k.local, k.peer
	if p.inbound {
		from, to = to, from
	}
	exact := p.from == from && p.to == to
	usesPair := p.from == k.local && p.to == k.peer || p.from == k.peer && p.to == k.local
	if p.iface != k.iface && !usesPair {
		return true
	}
	// Established flows are evaluated on every packet. A generic established
	// accept must not bypass this decision, even after the agent exits.
	return p.iface == k.iface && exact && !k.withdrawn && k.now < k.expires
}

func TestGREKernelLeaseModelFailsClosedForOpenSessionsAndIsolatesNeighbors(t *testing.T) {
	left := greKernelLeaseModel{iface: "gre-l3", local: netip.MustParseAddr("172.23.197.1"), peer: netip.MustParseAddr("172.23.197.2")}
	right := greKernelLeaseModel{iface: "gre-l4", local: left.peer, peer: left.local}
	out := greKernelPacket{iface: left.iface, from: left.local, to: left.peer}
	in := greKernelPacket{iface: left.iface, from: left.peer, to: left.local, inbound: true}
	rightIn := greKernelPacket{iface: right.iface, from: left.local, to: left.peer, inbound: true}
	direct := greKernelPacket{iface: "eth0", from: netip.MustParseAddr("198.51.100.8"), to: netip.MustParseAddr("198.51.100.9"), established: true}
	awg := greKernelPacket{iface: "awg-l1", from: netip.MustParseAddr("172.24.35.2"), to: netip.MustParseAddr("172.24.35.3"), established: true}
	for _, stage := range []struct {
		name               string
		change             func(*testing.T)
		wantLeft, wantPair bool
	}{
		{"before activation", func(*testing.T) {}, false, false},
		{"partial activation", func(t *testing.T) {
			if !left.selectLink(7, 30*time.Second) {
				t.Fatal("left lease refused")
			}
		}, true, false},
		{"both ends active", func(t *testing.T) {
			if !right.selectLink(7, 30*time.Second) {
				t.Fatal("right lease refused")
			}
		}, true, true},
		{"agent lost before expiry", func(t *testing.T) {
			left.now, right.now = 29*time.Second, 29*time.Second
			if left.selectLink(7, 30*time.Second) {
				t.Fatal("replay renewed lease")
			}
		}, true, true},
		{"expiry while agents are absent", func(*testing.T) {
			left.now, right.now = 30*time.Second, 30*time.Second
		}, false, false},
		{"remove-only retry after outage", func(t *testing.T) {
			left.now, right.now = 61*time.Second, 61*time.Second
			if !left.withdraw(8) || !left.withdraw(8) || !right.withdraw(8) ||
				left.selectLink(7, 30*time.Second) || left.selectLink(8, 30*time.Second) {
				t.Fatal("incorrect withdrawal or replay state")
			}
		}, false, false},
	} {
		t.Run(stage.name, func(t *testing.T) {
			stage.change(t)
			for _, established := range []bool{false, true} {
				out.established, in.established, rightIn.established = established, established, established
				if left.passes(out) != stage.wantLeft || left.passes(in) != stage.wantLeft ||
					(left.passes(out) && right.passes(rightIn)) != stage.wantPair {
					t.Fatalf("wrong GRE decision (established=%t)", established)
				}
			}
			if !left.passes(direct) || !left.passes(awg) {
				t.Fatal("GRE gate affected neighboring traffic")
			}
			bypass := out
			bypass.iface = direct.iface
			if left.passes(bypass) {
				t.Fatal("GRE tuple escaped over Direct")
			}
		})
	}
}
