package nativegre

import (
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestValidateLinuxProjection(t *testing.T) {
	for _, tc := range []struct {
		name string
		side Side
	}{
		{name: "entry", side: EntrySide},
		{name: "exit", side: ExitSide},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := compiledLinuxProjection(t, tc.side)
			if err := validateLinuxProjection(plan); err != nil {
				t.Fatalf("compiled projection rejected: %v", err)
			}

			// A fixed placeholder of 1 or 2 would collide with this drawing.
			plan.Tunnel.UnderlayIndex = 1
			for i := range plan.Rules {
				if !plan.Rules[i].Ingress.Local {
					plan.Rules[i].Ingress.Interface = 2
				}
			}
			if err := validateLinuxProjection(plan); err != nil {
				t.Fatalf("projection with occupied low indices rejected: %v", err)
			}
			plan.Tunnel.UnderlayIndex = math.MaxInt32
			if err := validateLinuxProjection(plan); err != nil {
				t.Fatalf("projection with maximum underlay index rejected: %v", err)
			}
		})
	}
}

func TestValidateLinuxProjectionRejectsMutations(t *testing.T) {
	entry := compiledLinuxProjection(t, EntrySide)
	exit := compiledLinuxProjection(t, ExitSide)
	for _, tc := range []struct {
		name    string
		useExit bool
		mutate  func(*NetlinkPlan)
	}{
		{name: "missing namespace", mutate: func(p *NetlinkPlan) { p.Owner.Namespace = 0 }},
		{name: "missing node", mutate: func(p *NetlinkPlan) { p.Owner.NodeID = uuid.Nil }},
		{name: "missing link", mutate: func(p *NetlinkPlan) { p.Owner.LinkID = uuid.Nil }},
		{name: "missing generation", mutate: func(p *NetlinkPlan) { p.Owner.Generation = uuid.Nil }},
		{name: "missing attempt", mutate: func(p *NetlinkPlan) { p.Owner.AttemptID = uuid.Nil }},
		{name: "missing digest", mutate: func(p *NetlinkPlan) { p.Owner.Digest = [32]byte{} }},
		{name: "zero revision", mutate: func(p *NetlinkPlan) { p.Owner.Revision = 0 }},
		{name: "revision overflow", mutate: func(p *NetlinkPlan) { p.Owner.Revision = 1 << 63 }},
		{name: "unknown side", mutate: func(p *NetlinkPlan) { p.Owner.Side = 0 }},
		{name: "inconsistent side", mutate: func(p *NetlinkPlan) { p.Owner.Side = ExitSide }},
		{name: "wrong tunnel name", mutate: func(p *NetlinkPlan) { p.Tunnel.Name = tunnelName(testID(90)) }},
		{name: "matching name invalid key", mutate: func(p *NetlinkPlan) { p.Tunnel.Key = 0 }},
		{name: "matching name invalid inner peer", mutate: func(p *NetlinkPlan) { p.Tunnel.RemoteInner = p.Tunnel.LocalInner.Addr() }},
		{name: "matching name invalid underlay", mutate: func(p *NetlinkPlan) { p.Tunnel.UnderlayIndex = 0 }},
		{name: "matching name invalid MTU", mutate: func(p *NetlinkPlan) { p.Tunnel.MTU = NativeGREMinMTU - 1 }},
		{name: "negative ingress", mutate: func(p *NetlinkPlan) { p.Rules[0].Ingress.Interface = -1 }},
		{name: "invalid local ingress", mutate: func(p *NetlinkPlan) { p.Rules[1].Ingress.Interface = 1 }},
		{name: "main route table", mutate: func(p *NetlinkPlan) { p.Rules[0].Table = 254 }},
		{name: "duplicate priority", mutate: func(p *NetlinkPlan) { p.Rules[1].Priority = p.Rules[0].Priority }},
		{name: "missing terminal route", mutate: func(p *NetlinkPlan) { p.Routes = p.Routes[:len(p.Routes)-1] }},
		{name: "changed forwarding metric", mutate: func(p *NetlinkPlan) { p.Routes[0].Metric++ }},
		{name: "changed terminal metric", mutate: func(p *NetlinkPlan) { p.Routes[1].Metric++ }},
		{name: "changed route order", mutate: func(p *NetlinkPlan) { p.Routes[0], p.Routes[1] = p.Routes[1], p.Routes[0] }},
		{name: "changed rule order", mutate: func(p *NetlinkPlan) { p.Rules[0], p.Rules[1] = p.Rules[1], p.Rules[0] }},
		{name: "exit selector destination", useExit: true, mutate: func(p *NetlinkPlan) { p.Routes[0].Destination = defaultIPv4 }},
		{name: "different exit uplinks", useExit: true, mutate: func(p *NetlinkPlan) { p.Rules[1].Ingress.Interface++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := entry
			if tc.useExit {
				plan = exit
			}
			plan.Routes, plan.Rules = slices.Clone(plan.Routes), slices.Clone(plan.Rules)
			tc.mutate(&plan)
			if err := validateLinuxProjection(plan); !errors.Is(err, ErrNativeGREInvalid) {
				t.Fatalf("want invalid projection, got %v", err)
			}
		})
	}
}

func compiledLinuxProjection(t *testing.T, side Side) NetlinkPlan {
	t.Helper()
	f := testFixture()
	local, peer := f.entry, f.exit
	if side == ExitSide {
		local, peer = peer, local
	}
	drawing, err := Compile(f.plan, f.pair, local, peer.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return drawing.Netlink
}
