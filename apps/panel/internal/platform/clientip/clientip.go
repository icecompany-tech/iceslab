// Package clientip answers who the client is: one function, from the number of
// trusted proxies (Bk-K13). Limits, gates and the journal read only this.
package clientip

import (
	"net"
	"net/netip"
	"strings"
)

// Resolver holds the hop count the install set.
type Resolver struct {
	hops int
}

// New makes a Resolver trusting the nearest hops addresses of the chain.
func New(hops int) Resolver {
	return Resolver{hops: hops}
}

// From returns the client's address the way the old backend reads it
// (proxy-addr with a hop count, lib/util/ip.ts:37): the chain is the socket peer
// and then X-Forwarded-For from the right, the nearest hops are trusted and the
// client is the next one. A chain shorter than that stops at its far end, so a
// client cannot choose by sending more or fewer entries.
func (r Resolver) From(remoteAddr string, forwardedFor []string) string {
	addrs := append([]string{peerOf(remoteAddr)}, splitForwarded(strings.Join(forwardedFor, ", "))...)
	if r.hops <= 0 {
		return addrs[0]
	}
	if r.hops >= len(addrs) {
		return addrs[len(addrs)-1]
	}
	return addrs[r.hops]
}

func peerOf(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// splitForwarded lists the header's entries nearest first, without the empty ones.
func splitForwarded(header string) []string {
	parts := strings.Split(header, ",")
	out := make([]string, 0, len(parts))
	for i := len(parts) - 1; i >= 0; i-- {
		if p := strings.Trim(parts[i], " \t"); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// IsPublicRoutable says whether an address is safe to ban: not loopback, private,
// link-local, CGNAT, multicast, documentation or unspecified. Decided on the
// parsed address (Bk-6), so the long form of loopback and all of fe80::/10 count.
func IsPublicRoutable(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	for _, p := range nonPublic() {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

func nonPublic() []netip.Prefix {
	return []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("2001:db8::/32"),
	}
}
