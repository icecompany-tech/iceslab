package nativegre

import (
	"net/netip"
	"slices"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Prepared claims may describe only a subset of reserved resources. A live
// permit must account for the complete projection observed by Linux: one
// tunnel and local host route, plus each policy table and selector. The
// default entry route is omitted from the inventory, as are terminal drops.
func matchesActiveResources(r wire.NativeGRELocalResources, p wire.NativeGREPlan) bool {
	end, peer := p.Entry, p.Exit
	exit := r.NodeID == p.Exit.NodeID
	if exit {
		end, peer = peer, end
	}
	n := len(p.Policies)
	if n == 0 || r.NodeID != end.NodeID || len(r.Tunnels) != 1 || len(r.Addresses) != 1 || r.Addresses[0] != end.Inner.Addr() ||
		len(r.Tables) != n || len(r.Priorities) != n || len(r.AssignedSNAT) != 0 {
		return false
	}
	tunnel := wire.NativeGRETunnelClaim{LocalOuter: end.Outer, RemoteOuter: peer.Outer, Key: p.Key}
	snats := 0
	if exit {
		snats = n
	}
	if r.Tunnels[0] != tunnel || len(r.SNAT) != snats || len(r.Routes) != 1+snats ||
		!slices.Contains(r.Routes, netip.PrefixFrom(end.Inner.Addr(), 32)) {
		return false
	}
	for _, policy := range p.Policies {
		table, priority := policy.EntryTable, policy.EntryPriority
		if exit {
			table, priority = policy.ExitTable, policy.ExitPriority
			if !slices.Contains(r.SNAT, policy.SNAT) || !slices.Contains(r.Routes, policy.Source) {
				return false
			}
		}
		if !slices.Contains(r.Tables, table) || !slices.Contains(r.Priorities, priority) {
			return false
		}
	}
	return true
}
