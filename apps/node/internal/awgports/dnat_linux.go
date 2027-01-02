package awgports

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A plan is not an installation receipt. Keep the compiler local until
// both GRE ends can authorize the same publication. A closed table is a
// tombstone: do not remove or rearm it while old conntrack tuples exist.
func (c *PortClaim) dnat(ctx context.Context) (string, error) {
	p, err := c.Check(ctx)
	if err != nil {
		return "", err
	}
	batch, err := dnatBatch(p, c.instance, time.Now())
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil || c.lifetime.Err() != nil || !c.state.CompareAndSwap(claimHeld, claimStaged) {
		return "", ErrPortCheckUncertain
	}
	return batch, nil
}

func dnatTable(p ExitObservation) string {
	return fmt.Sprintf("ice_port_%x_%d", p.Reservation.Ref.ID[:], p.Reservation.Ref.Version)
}

func permitSet(instance uuid.UUID) string {
	return fmt.Sprintf("permit_%x", instance[:])
}

// All batches must be atomic. Exclusive creation of "activated" serializes
// the first grant against cancellation inside the kernel. Keep that chain
// even when the permit expires. A duplicate grant cannot refill the set.
func (c *PortClaim) armDNAT(ctx context.Context) (string, error) {
	p, err := c.Check(ctx)
	if err != nil {
		return "", err
	}
	ttl := time.Until(p.RouteUntil.Truncate(time.Second)).Milliseconds()
	if ttl <= 0 || ctx.Err() != nil || c.lifetime.Err() != nil || c.instance == uuid.Nil || c.state.Load() != claimStaged {
		return "", ErrPortCheckUncertain
	}
	table := dnatTable(p)
	return fmt.Sprintf("create chain ip %s activated\nadd element ip %s %s { %d timeout %dms }\n", table, table, permitSet(c.instance), p.Uplink, ttl), nil
}

// Withdrawal is idempotent even when the grant was lost. A missing set
// indicates a different socket holder. Never accept that as a cleanup ACK.
// The empty gate must continue blocking packets from old conntrack tuples.
func (c *PortClaim) closeDNAT() (string, error) {
	if c == nil || c.release == nil || c.instance == uuid.Nil {
		return "", ErrInvalidPortCheck
	}
	return withdrawDNAT(c.proof, c.instance), nil
}

func withdrawDNAT(p ExitObservation, id uuid.UUID) string {
	table := dnatTable(p)
	return fmt.Sprintf("add chain ip %s activated\nflush set ip %s %s\nadd chain ip %s withdrawn_%x\n", table, table, permitSet(id), table, id[:])
}

// Cancellation before any installation reserves only the table name, so a
// delayed prepare fails without installing hooks over a later reservation.
// EEXIST requires inspection, never a blind retry or a successful receipt.
func (c *PortClaim) cancelUninstalledDNAT() (string, error) {
	if c == nil || c.release == nil {
		return "", ErrInvalidPortCheck
	}
	return fmt.Sprintf("create table ip %s\n", dnatTable(c.proof)), nil
}

// Only an unused preparation can remove its hooks immediately. If a grant
// won the race, the exclusive create fails and the whole batch rolls back.
// In that case the caller must close the gate and verify flow cleanup.
func (c *PortClaim) cancelPreparedDNAT() (string, error) {
	if c == nil || c.release == nil || c.instance == uuid.Nil {
		return "", ErrInvalidPortCheck
	}
	table := dnatTable(c.proof)
	var b strings.Builder
	fmt.Fprintf(&b, "create chain ip %s activated\nflush set ip %s %s\n", table, table, permitSet(c.instance))
	for _, chain := range []string{"publish", "local_guard", "forwarded", "translated"} {
		fmt.Fprintf(&b, "delete chain ip %s %s\n", table, chain)
	}
	return b.String(), nil
}

// dnatBatch emits one exclusive IPv4 table per reservation. Execute with
// TZ=UTC. The absolute cutoff bounds delayed installation and the timed
// set prevents a clock rollback from extending an installed gate.
// Flush the permit set atomically on withdrawal. Removing only the NAT
// rules leaves established mappings active in both directions.
func dnatBatch(p ExitObservation, instance uuid.UUID, now time.Time) (string, error) {
	r := p.Reservation
	if instance == uuid.Nil || !p.valid(r.Ref, now) {
		return "", ErrPortCheckUncertain
	}
	cutoff := p.RouteUntil.UTC().Truncate(time.Second)
	name := dnatTable(p)
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("create table ip %s", name)
	gate := permitSet(instance)
	line("add set ip %s %s { type iface_index; flags timeout; }", name, gate)
	line("add map ip %s targets { type inet_service : ipv4_addr . inet_service; }", name)
	line("add set ip %s pairs { type inet_service . inet_service; }", name)
	line("add set ip %s returned { type inet_service . inet_service; }", name)
	// Keep element lists bounded even for a range ending at port 65535.
	for start := int(r.First); start <= int(r.Last); start += 128 {
		var targets, pairs, returned []string
		for port := start; port <= min(start+127, int(r.Last)); port++ {
			peer := int(r.PeerFirst) + port - int(r.First)
			targets = append(targets, fmt.Sprintf("%d : %s . %d", port, r.PeerIP, peer))
			pairs = append(pairs, fmt.Sprintf("%d . %d", port, peer))
			returned = append(returned, fmt.Sprintf("%d . %d", port, port))
		}
		line("add element ip %s targets { %s }", name, strings.Join(targets, ", "))
		line("add element ip %s pairs { %s }", name, strings.Join(pairs, ", "))
		line("add element ip %s returned { %s }", name, strings.Join(returned, ", "))
	}

	line("add chain ip %s publish { type nat hook prerouting priority -105; policy accept; }", name)
	line("add chain ip %s local_guard { type filter hook input priority -15; policy accept; }", name)
	line("add chain ip %s forwarded { type filter hook forward priority -15; policy accept; }", name)
	line("add chain ip %s translated { type filter hook postrouting priority 305; policy accept; }", name)
	ports := fmt.Sprint(r.First)
	if r.Last != r.First {
		ports += fmt.Sprintf("-%d", r.Last)
	}
	clock := fmt.Sprintf("meta time < %q", cutoff.Format("2006-01-02 15:04:05"))
	public := fmt.Sprintf("ip daddr %s %s dport %s", r.LocalIP, r.Transport, ports)
	line("add rule ip %s publish meta iif @"+gate+" %s %s dnat ip to %s dport map @targets", name, clock, public, r.Transport)
	// No fall-through to a local service when the permit has expired.
	line("add rule ip %s local_guard %s counter drop", name, public)

	// A connection tracking hit alone never authorizes another packet.
	// Verify both the original tuple and the actual translated peer.
	scope := fmt.Sprintf("meta l4proto %s ct original ip daddr %s ct original proto-dst %s", r.Transport, r.LocalIP, ports)
	original := fmt.Sprintf("ct direction original %s", scope)
	reply := fmt.Sprintf("ct direction reply %s", scope)
	line("add rule ip %s forwarded %s ct status dnat ct state { new, established } meta iif @"+gate+" meta oif %d ip daddr %s ct original proto-dst . %s dport @pairs %s counter accept", name, original, p.TunnelIndex, r.PeerIP, r.Transport, clock)
	line("add rule ip %s forwarded %s ct status dnat ct state established meta oif @"+gate+" meta iif %d ip saddr %s ct original proto-dst . %s sport @pairs %s counter accept", name, reply, p.TunnelIndex, r.PeerIP, r.Transport, clock)
	line("add rule ip %s forwarded %s counter drop", name, original)
	line("add rule ip %s forwarded %s counter drop", name, reply)
	// Check the actual externally visible source after reverse NAT.
	line("add rule ip %s translated %s ct status dnat meta oif @"+gate+" meta iif %d ip saddr %s ct original proto-dst . %s sport @returned %s counter accept", name, reply, p.TunnelIndex, r.LocalIP, r.Transport, clock)
	line("add rule ip %s translated %s counter drop", name, reply)
	return b.String(), nil
}
