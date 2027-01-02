package nativegre

import (
	"net/netip"
	"testing"
)

func TestActiveResourcesRequireCompleteProjection(t *testing.T) {
	f := newFixture(t)
	r := Record{Plan: f.plan}
	for _, side := range []Side{Entry, Exit} {
		full := r.liveTestClaim(side).Resources
		if !matchesActiveResources(full, f.plan) {
			t.Fatalf("rejected complete %s", side)
		}
		for _, field := range []string{"all", "node", "tunnel", "address", "host route", "table", "priority", "snat", "source"} {
			bad := r.liveTestClaim(side).Resources
			switch field {
			case "all":
				bad = emptyTestResources(bad.NodeID)
			case "node":
				bad.NodeID = f.plan.Entry.NodeID
				if side == Entry {
					bad.NodeID = f.plan.Exit.NodeID
				}
			case "tunnel":
				bad.Tunnels = bad.Tunnels[:0]
			case "address":
				bad.Addresses = bad.Addresses[:0]
			case "host route":
				bad.Routes[0] = netip.MustParsePrefix("192.0.2.12/32")
			case "table":
				bad.Tables = bad.Tables[:0]
			case "priority":
				bad.Priorities = bad.Priorities[:0]
			case "snat":
				if side == Entry {
					bad.SNAT = append(bad.SNAT, f.plan.Policies[0].SNAT)
				} else {
					bad.SNAT = bad.SNAT[:0]
				}
			case "source":
				if side == Entry {
					bad.Routes = append(bad.Routes, f.plan.Policies[0].Source)
				} else {
					bad.Routes = bad.Routes[:1]
				}
			}
			if matchesActiveResources(bad, f.plan) {
				t.Errorf("accepted incorrect %s %s", side, field)
			}
		}
	}
}
