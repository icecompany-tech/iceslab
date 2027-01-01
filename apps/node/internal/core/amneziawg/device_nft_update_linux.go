//go:build linux

package amneziawg

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"
)

// The isolated kernel test may inspect this bounded stage. Public callers
// still receive the same generic failure without nft output or peer data.
type nftFailureStage string

func (nftFailureStage) Error() string { return errDeviceFence.Error() }
func (nftFailureStage) Unwrap() error { return errDeviceFence }

var nftDirections = []struct {
	hook, index, address string
	priority             int
}{{"prerouting", "iif", "saddr", -310}, {"postrouting", "oif", "daddr", 210}}

type nftUpdate struct {
	next, added, removed []nftPeer
	renew                []nftExtension
}

type nftExtension struct {
	old, next nftPeer
}

func planNFTUpdate(current []nftPeer, leases []DeviceFenceLease, before, now time.Time) (nftUpdate, error) {
	var p nftUpdate
	if leases == nil || len(leases) > 256 || now.Unix() <= 0 {
		return p, errDeviceFence
	}
	old := make(map[netip.Addr]nftPeer, len(current))
	for _, v := range current {
		old[v.IP] = v
	}
	ordered := slices.Clone(leases)
	slices.SortFunc(ordered, func(a, b DeviceFenceLease) int { return a.IP.Compare(b.IP) })
	for i, lease := range ordered {
		if !lease.IP.Is4() || !lease.IP.IsPrivate() || i > 0 && ordered[i-1].IP == lease.IP ||
			lease.Until.Nanosecond() != 0 || lease.Until.Unix() > now.Unix()+120 || nftRemaining(lease, now) <= 0 {
			return nftUpdate{}, errDeviceFence
		}
		prior, exists := old[lease.IP]
		if exists && prior.Until == lease.Until {
			p.next = append(p.next, prior)
			delete(old, lease.IP)
			continue
		}
		next := nftPeer{lease, nftToken()}
		if !before.IsZero() {
			if !exists || prior.Until != before || nftRemaining(prior.DeviceFenceLease, now) <= 0 ||
				!lease.Until.After(before) || lease.Until.Unix() <= before.Unix() {
				return nftUpdate{}, errDeviceFence
			}
			p.renew = append(p.renew, nftExtension{prior, next})
		} else if exists {
			// A changed address owner must be closed in a separate commit.
			return nftUpdate{}, errDeviceFence
		} else {
			p.added = append(p.added, next)
		}
		p.next = append(p.next, next)
	}
	if !before.IsZero() && len(p.renew) == 0 {
		return nftUpdate{}, errDeviceFence
	}
	for _, v := range current {
		if _, ok := old[v.IP]; !ok {
			continue
		}
		if !before.IsZero() && !slices.ContainsFunc(p.renew, func(e nftExtension) bool { return e.old.key == v.key }) && nftRemaining(v.DeviceFenceLease, now) > 0 {
			return nftUpdate{}, errDeviceFence
		}
		p.removed = append(p.removed, v)
	}
	return p, nil
}

func nftRemaining(v DeviceFenceLease, now time.Time) int64 {
	return min(v.Until.UTC().Sub(now.UTC()), v.Until.Sub(now)).Milliseconds()
}

func (d *NFTDeviceFence) guards(b *strings.Builder, peers []nftPeer) {
	for _, s := range nftDirections {
		chain := d.table + " guard_" + s.index
		if !d.beforeLink {
			fmt.Fprintf(b, "add rule inet %s meta %s %d meta %sname != %q counter drop\n", chain, s.index, d.index, s.index, d.name)
		}
		for _, v := range peers {
			fmt.Fprintf(b, "add rule inet %s meta %sname %q meta %s %d ip %s %s ip %s @%s ip %s @%s_limit meta time < %q counter return\n",
				chain, s.index, d.name, s.index, d.index, s.address, v.IP, s.address, v.key, s.address, v.key, v.Until.UTC().Format(time.DateTime))
		}
		fmt.Fprintf(b, "add rule inet %s meta %sname %q counter drop\n", chain, s.index, d.name)
	}
}

// The empty chain is a per-instance ownership witness. If another table
// replaces ours, the first operation fails and the whole transaction aborts.
func (d *NFTDeviceFence) assertOwner(b *strings.Builder) {
	fmt.Fprintf(b, "delete chain inet %s %s\ncreate chain inet %s %s\n", d.table, d.owner, d.table, d.owner)
}

func (d *NFTDeviceFence) begin(b *strings.Builder) {
	d.assertOwner(b)
	for _, s := range nftDirections {
		fmt.Fprintf(b, "flush chain inet %s guard_%s\n", d.table, s.index)
	}
}

func (d *NFTDeviceFence) createSet(b *strings.Builder, v nftPeer) {
	fmt.Fprintf(b, "create set inet %s %s { type ipv4_addr; flags dynamic,timeout; timeout 120s; size 2; }\n", d.table, v.key)
}

// A relative timeout begins in the kernel, not when we compute it.
// Set a hard limit in a separate, unreachable set first. The interval
// reserved here covers the whole transaction, including the reply.
const nftLimitMargin = 300 * time.Millisecond

func (p nftUpdate) incoming() []nftPeer {
	items := slices.Clone(p.added)
	for _, pair := range p.renew {
		items = append(items, pair.next)
	}
	return items
}

// Prepared timers have fresh random names. nft refuses to delete any
// set referenced by a rule. The ownership check and the deletes are in
// one transaction and never flush hooks or change a neighbor's timers.
func (d *NFTDeviceFence) discardPending(ctx context.Context) {
	if d.pendingLimits != "" {
		if _, err := d.nft(ctx, d.pendingLimits, "-f", "-"); err == nil {
			d.pendingLimits = ""
		}
	}
}

func (d *NFTDeviceFence) prepareLimits(ctx context.Context, p nftUpdate, start time.Time) error {
	if d.pendingLimits != "" {
		return nftFailureStage("timer-pending")
	}
	var stage, discard strings.Builder
	d.assertOwner(&stage)
	d.assertOwner(&discard)
	for _, v := range p.incoming() {
		ms := nftRemaining(v.DeviceFenceLease, start) - nftLimitMargin.Milliseconds()
		if ms <= 0 {
			return nftFailureStage("timer-expired")
		}
		v.key += "_limit"
		d.createSet(&stage, v)
		fmt.Fprintf(&stage, "add element inet %s %s { %s timeout %dms, 127.0.0.1 timeout %dms }\n", d.table, v.key, v.IP, ms, ms)
		fmt.Fprintf(&discard, "delete set inet %s %s\n", d.table, v.key)
	}
	d.pendingLimits = discard.String()
	if d.commit(ctx, &stage) != nil {
		return nftFailureStage("timer-commit")
	}
	// Reserve an extra tick for kernel timer quantization. The clock
	// used for this measurement is monotonic, even on a UTC rollback.
	if elapsed := time.Since(start); elapsed < 0 || elapsed > nftLimitMargin-50*time.Millisecond {
		// The new objects are still unreachable even on cleanup failure.
		d.discardPending(ctx)
		return nftFailureStage("timer-window")
	}
	if d.readPrior(ctx, p, true) != nil {
		return nftFailureStage("timer-readback")
	}
	return nil
}

func (d *NFTDeviceFence) removeSets(b *strings.Builder, removed []nftPeer) {
	for _, v := range removed {
		fmt.Fprintf(b, "delete set inet %s %s\ndelete set inet %s %s_limit\n", d.table, v.key, d.table, v.key)
	}
}

func (d *NFTDeviceFence) install(ctx context.Context, p nftUpdate) error {
	if err := d.publish(ctx, p); err != nil {
		return err
	}
	d.publishing = nil
	d.pendingLimits = ""
	d.peers = p.next
	return nil
}

// Keep both exact plans across a lost reply. An applied publication
// references its limit sets and the kernel refuses to delete them.
func (d *NFTDeviceFence) publish(ctx context.Context, p nftUpdate) error {
	d.publishing = &p
	if len(p.added)+len(p.renew) > 0 {
		if err := d.prepareLimits(ctx, p, time.Now()); err != nil {
			return err
		}
	}
	var b strings.Builder
	d.begin(&b)
	now := time.Now()
	for _, v := range p.added {
		ms := nftRemaining(v.DeviceFenceLease, now)
		if ms <= 0 {
			return errDeviceFence
		}
		d.createSet(&b, v)
		// One address for traffic and one loopback witness for a renewal.
		// Never rebuild the timed set of an unchanged neighbor.
		fmt.Fprintf(&b, "add element inet %s %s { %s timeout %dms, 127.0.0.1 timeout %dms }\n", d.table, v.key, v.IP, ms, ms)
	}
	if len(p.renew) > 0 {
		if err := d.extend(ctx, &b, p); err != nil {
			return err
		}
	} else {
		d.removeSets(&b, p.removed)
		d.guards(&b, p.next)
		if d.commit(ctx, &b) != nil {
			return errDeviceFence
		}
	}
	return nil
}

func (p nftUpdate) activation() string {
	return "activate_" + p.renew[0].next.key
}

func (p nftUpdate) transition() []nftPeer {
	return slices.Concat(p.next, p.removed)
}

func (d *NFTDeviceFence) removeActivation(b *strings.Builder, p nftUpdate) {
	fmt.Fprintf(b, "flush chain inet %s %s\ndelete chain inet %s %s\n", d.table, p.activation(), d.table, p.activation())
}

// Only the intersection of unchanged grants can survive a lost reply.
// All three kernel states are bound to this instance's random identifiers.
// The caller holds mu and has already checked the old roster for additions.
func (d *NFTDeviceFence) recoverPublication(ctx context.Context, leases []DeviceFenceLease, prior nftUpdate) (nftUpdate, error) {
	p := *d.publishing
	after, err := planNFTUpdate(p.next, leases, time.Time{}, time.Now())
	if err != nil || len(after.added) != 0 {
		return nftUpdate{}, errDeviceFence
	}
	d.discardPending(ctx)
	if d.readPrior(ctx, prior, false) == nil {
		return prior, nil
	}
	previous := d.peers
	d.peers = p.next
	if d.readPrior(ctx, after, false) == nil {
		return after, nil
	}
	d.peers = previous
	if len(p.renew) == 0 {
		return nftUpdate{}, errDeviceFence
	}

	// An interrupted extension can leave both timers and the temporary
	// output hook. Disarm only that hook, without touching either guard.
	// Require exact readback of both versions before narrowing the rules.
	var stop strings.Builder
	d.assertOwner(&stop)
	d.removeActivation(&stop, p)
	_ = d.commit(ctx, &stop)
	after.removed = append(after.removed, p.removed...)
	d.peers = p.transition()
	if d.readPrior(ctx, after, false) != nil {
		d.peers = previous
		return nftUpdate{}, errDeviceFence
	}
	return after, nil
}

// A normal replacement transaction can be committed after the prior
// deadline. Instead, stage empty sets alongside the old rules. Only a
// local, marked datagram under the old kernel timeout AND UTC cutoff can
// populate them. Until then only the old grant can pass. The datagram
// goes to this socket's own loopback port, never through a peer.
func (d *NFTDeviceFence) extend(ctx context.Context, b *strings.Builder, p nftUpdate) error {
	if err := d.armExtension(ctx, b, p); err != nil {
		return err
	}
	// Remove the one-shot activation path together with the old grants.
	// Empty new sets deny traffic. Check verifies the actual elements before ACK.
	b.Reset()
	d.begin(b)
	d.removeActivation(b, p)
	d.removeSets(b, p.removed)
	d.guards(b, p.next)
	if d.commit(ctx, b) != nil {
		return nftFailureStage("renew-commit")
	}
	return nil
}

func (d *NFTDeviceFence) armExtension(ctx context.Context, b *strings.Builder, p nftUpdate) error {
	trigger, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nftFailureStage("renew-listen")
	}
	defer trigger.Close()
	addr := trigger.LocalAddr().(*net.UDPAddr)
	var token [4]byte
	rand.Read(token[:])
	mark := int(binary.BigEndian.Uint32(token[:])&0x7fffffff) | 1
	raw, err := trigger.SyscallConn()
	if err != nil {
		return nftFailureStage("renew-socket")
	}
	var optErr error
	if raw.Control(func(fd uintptr) { optErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, mark) }) != nil || optErr != nil {
		return nftFailureStage("renew-mark")
	}

	fmt.Fprintf(b, "create chain inet %s %s { type filter hook output priority -310; policy accept; }\n", d.table, p.activation())
	for _, pair := range p.renew {
		old, next := pair.old, pair.next
		ms := nftRemaining(next.DeviceFenceLease, time.Now())
		if ms <= 0 {
			return nftFailureStage("renew-elapsed")
		}
		d.createSet(b, next)
		fmt.Fprintf(b, "add rule inet %s %s meta oifname \"lo\" ip daddr 127.0.0.1 meta skuid 0 meta mark %d udp sport %d udp dport %d meta time < %q ip daddr @%s ip daddr @%s_limit ip daddr @%s_limit add @%s { %s timeout %dms } add @%s { ip daddr timeout %dms } counter\n",
			d.table, p.activation(), mark, addr.Port, addr.Port, old.Until.UTC().Format(time.DateTime), old.key, old.key, next.key, next.key, next.IP, ms, next.key, ms)
	}
	d.guards(b, p.transition())
	if d.commit(ctx, b) != nil {
		return nftFailureStage("renew-hook")
	}
	if err := trigger.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return nftFailureStage("renew-write-deadline")
	}
	if ctx.Err() == nil {
		if n, err := trigger.WriteToUDP(token[:], addr); err != nil || n != len(token) {
			return nftFailureStage("renew-send")
		}
	}
	return nil
}
