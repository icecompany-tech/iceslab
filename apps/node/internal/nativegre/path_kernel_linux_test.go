package nativegre

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestLinuxKernelPathChecks(t *testing.T) {
	ctx := t.Context()
	_, _, p := rpdbFixture(t, EntrySide)
	tunnel := p.Tunnel
	exact := Underlay{Interface: tunnel.UnderlayIndex, Source: tunnel.LocalOuter, Peer: tunnel.RemoteOuter, MTU: tunnel.MTU + nativeGREIPv4KeyedOverhead}
	observed := exact
	lookup := func(_ context.Context, ns uint64, local, peer netip.Addr, index int) (Underlay, error) {
		if ns != p.Owner.Namespace || local != exact.Source || peer != exact.Peer || index != exact.Interface {
			t.Fatal("wrong lookup scope")
		}
		return observed, nil
	}
	calls := 0
	forwarding := func(_ context.Context, ns uint64, ids []int, creating bool) error {
		calls++
		if ns != p.Owner.Namespace || creating || !slices.Contains(ids, 92) || !slices.Contains(ids, exact.Interface) || len(ids) != len(slices.Compact(slices.Sorted(slices.Values(ids)))) {
			t.Fatal("missing or repeated interface")
		}
		for _, rule := range p.Rules {
			if !rule.Ingress.Local && !slices.Contains(ids, rule.Ingress.Interface) {
				t.Fatal("unverified ingress")
			}
		}
		return nil
	}
	if err := checkKernelPathWith(ctx, p, 92, lookup, forwarding); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Underlay){
		func(u *Underlay) { u.MTU-- },
		func(u *Underlay) { u.Interface++ },
		func(u *Underlay) { u.Peer = u.Source },
		func(u *Underlay) { u.Source = u.Peer },
	} {
		observed = exact
		change(&observed)
		if err := checkKernelPathWith(ctx, p, 92, lookup, forwarding); !errors.Is(err, ErrNativeGREConflict) {
			t.Fatal("path drift allowed")
		}
	}
	if calls != 1 {
		t.Fatal("accepted mismatched route")
	}
}

func TestLinuxKernelPathAdmission(t *testing.T) {
	links, devices, _, _ := newGRELinkFixture(t)
	routes, rules, plan := rpdbFixtureAt(t, EntrySide, links.id.StoreID)
	devices.first.index, devices.last.index = 92, 92
	path := &pathFixture{observed: testFixture().entry}
	backend, err := NewLinuxNetlink(links, routes, path)
	if err != nil {
		t.Fatal(err)
	}
	reject := 0
	backend.checkPath = func(_ context.Context, _ NetlinkPlan, index int) error {
		if !path.held {
			t.Fatal("checked outside exclusive lease")
		}
		if index == reject {
			return ErrNativeGREUnready
		}
		return nil
	}
	ctx := t.Context()
	if err = backend.PrepareOwned(ctx, plan, path.observed.Token); !errors.Is(err, ErrNativeGREUnready) || len(devices.writes) != 0 || len(rules.writes) != 0 {
		t.Fatal("wrote before underlay confirmation")
	}
	reject = 92
	if err = backend.PrepareOwned(ctx, plan, path.observed.Token); !errors.Is(err, ErrNativeGREUnready) || devices.current == nil || len(rules.writes) != 0 {
		t.Fatal("wrote routes before tunnel path confirmation")
	}
	reject = -1
	if err = backend.PrepareOwned(ctx, plan, path.observed.Token); err != nil {
		t.Fatal(err)
	}
	reject = 0 // Changed defaults only affect future links.
	linkWrites, routeWrites := len(devices.writes), len(rules.writes)
	if err = backend.PrepareOwned(ctx, plan, path.observed.Token); err != nil || len(devices.writes) != linkWrites || len(rules.writes) != routeWrites {
		t.Fatalf("replay consulted new-link defaults or mutated state: %v", err)
	}
	reject = 92
	if err = backend.CheckOwned(ctx, plan); !errors.Is(err, ErrNativeGREUnready) {
		t.Fatal("admitted changed path")
	}
	if err = backend.RemoveProjection(ctx, plan); err != nil || devices.current != nil || len(rules.objects) != 0 {
		t.Fatalf("path failure blocked withdrawal: %v", err)
	}
}

func TestLinuxKernelPathIsolated(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_INVENTORY_LAB") != "1" {
		t.Skip("requires isolated inventory runner")
	}
	s, err := NewLinuxInventory(uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	dev, err := net.InterfaceByName("invPath")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ns := s.local.Namespace
	source := netip.MustParseAddr("10.78.0.11")
	peer := netip.MustParseAddr("10.78.0.21")
	actual, err := readKernelUnderlay(ctx, ns, source, peer, dev.Index)
	if err != nil || actual != (Underlay{Interface: dev.Index, Source: source, Peer: peer, MTU: 1440}) {
		t.Fatalf("route MTU or source mismatch: %v", err)
	}
	for _, blocked := range []netip.Addr{source, netip.MustParseAddr("198.18.11.1")} {
		if _, err = readKernelUnderlay(ctx, ns, source, blocked, dev.Index); err == nil {
			t.Fatal("local or prohibited path accepted")
		}
	}
	if _, err = readKernelUnderlay(ctx, ns+1, source, peer, dev.Index); err == nil {
		t.Fatal("foreign namespace")
	}
	if err = checkGREForwarding(ctx, ns, []int{dev.Index}, true); err != nil {
		t.Fatalf("forwarding unavailable: %v", err)
	}
	strict, err := net.InterfaceByName("invStrict")
	if err != nil {
		t.Fatal(err)
	}
	if err = checkGREForwarding(ctx, ns, []int{dev.Index, strict.Index}, false); err == nil {
		t.Fatal("strict reverse-path filter accepted")
	}
}

func TestLinuxKernelPathProhibitedIsolated(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_INVENTORY_LAB") != "1" {
		t.Skip("requires isolated inventory runner")
	}
	s, err := NewLinuxInventory(uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	dev, err := net.InterfaceByName("invPath")
	if err != nil {
		t.Fatal(err)
	}
	src, dst := netip.MustParseAddr("10.78.0.11"), netip.MustParseAddr("10.78.0.22")
	if _, err = readGREGenericUnderlay(t.Context(), s.local.Namespace, src, dst, dev.Index); err != nil {
		t.Fatalf("generic route control unavailable: %v", err)
	}
	if path, err := readKernelUnderlay(t.Context(), s.local.Namespace, src, dst, dev.Index); err == nil || path != (Underlay{}) {
		t.Fatal("generic route accepted despite protocol 47 rule")
	}
}

func TestLinuxKernelBoundPathIsolated(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_INVENTORY_LAB") != "1" {
		t.Skip("requires isolated inventory runner")
	}
	s, err := NewLinuxInventory(uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	dev, err := net.InterfaceByName("invPath")
	if err != nil {
		t.Fatal(err)
	}
	other, err := net.InterfaceByName("invPeer")
	if err != nil {
		t.Fatal(err)
	}
	ns, ctx := s.local.Namespace, t.Context()
	src, dst := netip.MustParseAddr("10.78.0.11"), netip.MustParseAddr("10.78.0.23")
	if _, err = readGREGenericUnderlay(ctx, ns, src, dst, dev.Index); err == nil {
		t.Fatal("bound lookup bypassed oif prohibition")
	}
	if _, err = readKernelUnderlay(ctx, ns, src, dst, dev.Index); err == nil {
		t.Fatal("bound GRE route accepted")
	}
	if err = checkGREForwarding(ctx, ns, []int{dev.Index}, false); err != nil {
		t.Fatalf("strict default invalidated existing interface: %v", err)
	}
	if err = checkGREForwarding(ctx, ns, []int{dev.Index}, true); err == nil {
		t.Fatal("strict default accepted for creation")
	}
	if err = checkGREForwarding(ctx, ns, []int{dev.Index, other.Index}, false); err == nil {
		t.Fatal("interface with forwarding disabled accepted")
	}
}
