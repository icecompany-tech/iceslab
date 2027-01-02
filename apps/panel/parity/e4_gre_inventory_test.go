package parity_test

import (
	"net/netip"
	"strconv"
	"time"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Each simulated agent publishes immutable snapshots. Preparing a plan
// reserves resources without claiming traffic is allowed. A commit changes
// only the matching attempt on the receiving side.
func greFixtureTransition(s wire.NativeGREInventory, p wire.NativeGREPlan, f wire.NativeGREFence, path string) *wire.NativeGREInventory {
	revision, _ := strconv.ParseUint(s.Revision, 10, 63)
	s.Revision = strconv.FormatUint(revision+1, 10)
	s.ObservedAt = time.Now().UTC()
	prior := s.Managed
	s.Managed = nil
	for _, c := range prior {
		if c.LinkID == f.LinkID && c.AttemptID == f.AttemptID && c.Revision == f.Revision && c.PlanSHA256 == f.PlanSHA256 {
			if path == wire.NativeGRERevokePath {
				continue
			}
			if path == wire.NativeGRECommitPath {
				until := p.ValidUntil.UTC().Truncate(time.Second)
				c.ActiveUntil = &until
			}
		}
		s.Managed = append(s.Managed, c)
	}
	if path != wire.NativeGREPreparePath {
		return &s
	}
	end, peer := p.Entry, p.Exit
	exit := s.NodeID == p.Exit.NodeID
	if exit {
		end, peer = peer, end
	}
	r := fixtureGREInventory(end).Resources
	r.Addresses = []netip.Addr{end.Inner.Addr()}
	r.Tunnels = []wire.NativeGRETunnelClaim{{LocalOuter: end.Outer, RemoteOuter: peer.Outer, Key: p.Key}}
	r.Routes = []netip.Prefix{netip.PrefixFrom(end.Inner.Addr(), 32)}
	for _, rule := range p.Policies {
		table, priority := rule.EntryTable, rule.EntryPriority
		if exit {
			table, priority = rule.ExitTable, rule.ExitPriority
			r.Routes = append(r.Routes, rule.Source)
			r.SNAT = append(r.SNAT, rule.SNAT)
		}
		r.Tables = append(r.Tables, table)
		r.Priorities = append(r.Priorities, priority)
	}
	s.Managed = append(s.Managed, wire.NativeGREManagedClaim{LinkID: p.LinkID, AttemptID: p.AttemptID, Revision: p.Revision, PlanSHA256: f.PlanSHA256, Resources: r})
	return &s
}
