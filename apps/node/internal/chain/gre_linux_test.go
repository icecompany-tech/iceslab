package chain

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type fakeGRE struct {
	link         *greLink
	addr         *greAddress
	route        *greRoute
	other        *greLink
	foreignRoute *greRoute
	rules        []grePolicyRule
	underlayMTU  int
	routeMTU     int
	calls        [][]string
	mutations    int
	failAt       string
	lostCreate   bool
	omitAlias    bool
}

func (f *fakeGRE) run(_ context.Context, exe string, args ...string) ([]byte, error) {
	if exe != "fake-ip" {
		return nil, errors.New("unexpected tool")
	}
	f.calls = append(f.calls, slices.Clone(args))
	switch strings.Join(args, " ") {
	case "-j -d link show":
		links := []greLink{{Name: "eth0", MTU: f.underlayMTU, Flags: []string{"UP"}},
			{Name: "awg-l2", Flags: []string{"UP"}}}
		for _, link := range []*greLink{f.link, f.other} {
			if link != nil {
				links = append(links, *link)
			}
		}
		return json.Marshal(links)
	case "-j -d link show dev gre-l3":
		if f.link == nil {
			return nil, errors.New("missing GRE link")
		}
		return json.Marshal([]greLink{*f.link})
	case "-j -4 address show":
		addresses := []greAddress{{Name: "eth0", Addrs: []greAddressEntry{{"198.51.100.2", 24}}}}
		if f.addr != nil {
			addresses = append(addresses, *f.addr)
		}
		return json.Marshal(addresses)
	case "-j -N -4 route show table all":
		routes := []greRoute{{Dst: "default", Dev: "eth0"}}
		if f.route != nil {
			routes = append(routes, *f.route)
		}
		if f.foreignRoute != nil {
			routes = append(routes, *f.foreignRoute)
		}
		return json.Marshal(routes)
	case "-j -N -4 rule show":
		if f.rules == nil {
			return []byte("[]"), nil
		}
		return json.Marshal(f.rules)
	case "-j -4 route get 198.51.100.3 from 198.51.100.2":
		return json.Marshal([]greRoute{{Dev: "eth0", Metrics: json.RawMessage(`[{"mtu":` + strconv.Itoa(f.routeMTU) + `}]`)}})
	}
	if len(args) >= 3 && args[0] == "-4" && args[1] == "rule" {
		return nil, f.rule(args)
	}
	f.mutations++
	key := strings.Join(args[:2], " ")
	if key == "-4 address" || key == "-4 route" {
		key += " " + args[2]
	}
	if f.failAt == key {
		return nil, errors.New("synthetic command failure")
	}
	switch key {
	case "link add":
		if len(args) != 14 || args[2] != "name" || args[3] != "gre-l3" || args[4] != "alias" ||
			!slices.Equal(args[6:], []string{"type", "gre", "local", "198.51.100.2", "remote", "198.51.100.3", "dev", "eth0"}) {
			return nil, errors.New("unexpected link add")
		}
		if f.link != nil {
			return nil, errors.New("link already exists")
		}
		f.link = &greLink{Index: 101, Name: args[3]}
		if !f.omitAlias {
			f.link.Alias = args[5]
		}
		f.link.Info.Kind = args[7]
		f.link.Info.Data.Local, f.link.Info.Data.Peer, f.link.Info.Data.Link = args[9], args[11], args[13]
		if f.lostCreate {
			return nil, errors.New("synthetic lost create response")
		}
	case "-4 address add":
		if !slices.Equal(args, []string{"-4", "address", "add", "172.23.197.1/32", "dev", "gre-l3", "noprefixroute"}) {
			return nil, errors.New("unexpected address add")
		}
		f.addr = &greAddress{Name: "gre-l3", Addrs: []greAddressEntry{{"172.23.197.1", 32}}}
	case "-4 route add":
		if !slices.Equal(args, []string{"-4", "route", "add", "table", "100003", "172.23.197.2/32", "dev", "gre-l3", "scope", "link", "src", "172.23.197.1", "proto", "static"}) {
			return nil, errors.New("unexpected route add")
		}
		if f.link == nil || !slices.Contains(f.link.Flags, "UP") {
			return []byte("RTNETLINK answers: Network is down"), errors.New("synthetic status 2")
		}
		f.route = &greRoute{Table: json.RawMessage("100003"), Dst: "172.23.197.2", Dev: "gre-l3", Scope: "253", Src: "172.23.197.1", Proto: "4"}
	case "link set":
		if len(args) == 6 && args[2] == "dev" && args[3] == "gre-l3" && args[4] == "alias" {
			if f.link == nil || f.link.Alias != "" || slices.Contains(f.link.Flags, "UP") {
				return nil, errors.New("attempted to claim an existing link")
			}
			f.link.Alias = args[5]
			return nil, nil
		}
		if len(args) != 7 || args[2] != "dev" || args[3] != "gre-l3" || args[4] != "mtu" || args[6] != "up" {
			return nil, errors.New("unexpected link set")
		}
		f.link.MTU, _ = strconv.Atoi(args[5])
		f.link.Flags = []string{"UP"}
	case "link delete":
		if !slices.Equal(args, []string{"link", "delete", "dev", "gre-l3"}) || f.link == nil {
			return nil, errors.New("unexpected link deletion")
		}
		f.link, f.addr, f.route = nil, nil, nil
	default:
		return nil, errors.New("mutation outside the owned GRE resource")
	}
	return nil, nil
}

func TestGREPrepareConfirmsAliasAndRaisesLinkBeforeRoute(t *testing.T) {
	cfg, fake, spec := greFixture(t)
	fake.omitAlias = true
	m := newTestGRE(t, cfg)
	if _, err := m.Prepare(t.Context(), 7, spec); err != nil {
		t.Fatal(err)
	}
	state, err := m.load()
	if err != nil || fake.link == nil || fake.link.Alias != greAlias(state.Owner) || fake.route == nil ||
		!slices.Contains(fake.link.Flags, "UP") || fake.mutations != 5 {
		t.Fatalf("GRE setup did not confirm alias and raised route: mutations=%d err=%v", fake.mutations, err)
	}
	if err := m.Withdraw(t.Context(), spec.LinkID, 8); err != nil || fake.link != nil || fake.route != nil {
		t.Fatalf("owned link not cleaned up: %v", err)
	}
}

func TestGREAmbiguousCreateDoesNotClaimUnmarkedInterface(t *testing.T) {
	cfg, fake, spec := greFixture(t)
	fake.omitAlias, fake.lostCreate = true, true
	m := newTestGRE(t, cfg)
	if _, err := m.Prepare(t.Context(), 7, spec); !errors.Is(err, ErrGREConflict) || !strings.Contains(err.Error(), "missing ifalias") {
		t.Fatalf("ambiguous create did not report missing ownership: %v", err)
	}
	fake.lostCreate = false
	if _, err := m.Prepare(t.Context(), 7, spec); !errors.Is(err, ErrGREConflict) || fake.link == nil ||
		fake.link.Alias != "" || fake.route != nil || fake.mutations != 1 {
		t.Fatalf("replay claimed or changed an unmarked interface: mutations=%d err=%v", fake.mutations, err)
	}
}

func TestGREIPFailureReportsOnlyKnownCause(t *testing.T) {
	cfg, _, _ := greFixture(t)
	cfg.Run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("RTNETLINK answers: Network is down\n198.51.100.2 ownership tag"), errors.New("exit status 2")
	}
	_, err := newTestGRE(t, cfg).run(t.Context(), "-4", "route", "add")
	if err == nil || !strings.Contains(err.Error(), "network is down") || strings.Contains(err.Error(), "198.51.100.2") || strings.Contains(err.Error(), "ownership tag") {
		t.Fatalf("unsafe or incomplete diagnostic: %v", err)
	}
}

func (f *fakeGRE) rule(args []string) error {
	op := args[2]
	guard := []string{"-4", "rule", op, "pref", "16007", "to", "172.23.197.2/32", "protocol", "186", "type", "unreachable"}
	lookup := []string{"-4", "rule", op, "from", "172.23.197.1/32", "pref", "16006", "to", "172.23.197.2/32", "protocol", "186", "lookup", "100003"}
	rule := grePolicyRule{Dst: "172.23.197.2", Proto: json.RawMessage("186")}
	switch {
	case slices.Equal(args, guard):
		rule.Priority, rule.Action = 16007, json.RawMessage(`"unreachable"`)
	case slices.Equal(args, lookup):
		rule.Priority, rule.Src, rule.Table = 16006, "172.23.197.1", json.RawMessage("100003")
	default:
		return errors.New("unexpected policy argv")
	}
	i := slices.IndexFunc(f.rules, func(g grePolicyRule) bool { return g.Priority == rule.Priority })
	switch {
	case op == "add" && i < 0:
		f.rules = append(f.rules, rule)
	case op == "del" && i >= 0:
		f.rules = slices.Delete(f.rules, i, i+1)
	default:
		return errors.New("unexpected rule mutation")
	}
	return nil
}

func greFixture(t *testing.T) (GREConfig, *fakeGRE, GRESpec) {
	t.Helper()
	f := &fakeGRE{underlayMTU: 1500}
	cfg := GREConfig{Slot: 3, StatePath: filepath.Join(t.TempDir(), "gre.json"),
		IPBin: "fake-ip", Run: f.run, CanAdmin: func() error { return nil }}
	s := GRESpec{
		LinkID:     uuid.MustParse("12111111-1111-4111-8111-111111111111"),
		OuterLocal: netip.MustParseAddr("198.51.100.2"), OuterPeer: netip.MustParseAddr("198.51.100.3"),
		InnerLocal: netip.MustParseAddr("172.23.197.1"), InnerPeer: netip.MustParseAddr("172.23.197.2"),
		MTU: 1400,
	}
	return cfg, f, s
}

func newTestGRE(t *testing.T, cfg GREConfig) *GREManager {
	t.Helper()
	manager, err := NewGREManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestGREPrepareReplayRestoreAndWithdraw(t *testing.T) {
	ctx := t.Context()
	cfg, fake, spec := greFixture(t)
	m := newTestGRE(t, cfg)
	path, err := m.Prepare(ctx, 11, spec)
	if err != nil || path.Interface != "gre-l3" || path.Table != 100003 || fake.mutations != 4 {
		t.Fatalf("prepare path=%+v mutations=%d err=%v", path, fake.mutations, err)
	}
	if mode, err := os.Stat(cfg.StatePath); err != nil || mode.Mode().Perm() != 0o600 {
		t.Fatalf("intent permissions: %v %v", mode, err)
	}
	m = newTestGRE(t, cfg)
	if _, err := m.Prepare(ctx, 11, spec); err != nil || fake.mutations != 4 {
		t.Fatalf("duplicate mutated the tunnel: %v", err)
	}
	if err := m.Verify(ctx, spec.LinkID, 11, nil); !errors.Is(err, ErrGREUnverified) {
		t.Fatalf("missing probe: %v", err)
	}
	if err := m.Verify(ctx, spec.LinkID, 11, func(_ context.Context, got GREPath) error {
		if got != path {
			t.Fatalf("probe path changed: %+v", got)
		}
		return errors.New("peer unavailable")
	}); !errors.Is(err, ErrGREUnverified) {
		t.Fatalf("remote outage: %v", err)
	}
	if err := m.Verify(ctx, spec.LinkID, 11, func(context.Context, GREPath) error { return nil }); err != nil {
		t.Fatal(err)
	}

	fake.link, fake.addr, fake.route = nil, nil, nil
	if _, err := m.Prepare(ctx, 11, spec); err != nil || fake.mutations != 8 {
		t.Fatalf("restore mutations=%d err=%v", fake.mutations, err)
	}
	next := spec
	next.MTU = 1476
	if _, err := m.Prepare(ctx, 12, next); err != nil || fake.link.MTU != 1476 {
		t.Fatalf("next revision: %v", err)
	}
	if _, err := m.Prepare(ctx, 11, spec); !errors.Is(err, ErrGREStale) {
		t.Fatalf("old revision: %v", err)
	}
	if err := m.Withdraw(ctx, spec.LinkID, 13); err != nil {
		t.Fatal(err)
	}
	m = newTestGRE(t, cfg)
	if _, err := m.Prepare(ctx, 13, spec); !errors.Is(err, ErrGREStale) {
		t.Fatalf("withdrawn revision resurrected: %v", err)
	}
	if err := m.Withdraw(ctx, spec.LinkID, 13); err != nil || fake.link != nil || fake.route != nil {
		t.Fatalf("withdraw replay: %v", err)
	}
}

func TestGRERejectsInvalidOrForeignResources(t *testing.T) {
	tests := []struct {
		name   string
		change func(*GREConfig, *fakeGRE, *GRESpec)
		want   error
	}{
		{"mapped IPv6", func(_ *GREConfig, _ *fakeGRE, s *GRESpec) { s.OuterPeer = netip.MustParseAddr("::ffff:198.51.100.3") }, ErrGREInvalid},
		{"overlapping inner", func(_ *GREConfig, _ *fakeGRE, s *GRESpec) { s.InnerPeer = s.InnerLocal }, ErrGREInvalid},
		{"nonprivate inner", func(_ *GREConfig, _ *fakeGRE, s *GRESpec) { s.InnerPeer = netip.MustParseAddr("203.0.113.2") }, ErrGREInvalid},
		{"MTU range", func(_ *GREConfig, _ *fakeGRE, s *GRESpec) { s.MTU = 1477 }, ErrGREInvalid},
		{"MTU underlay", func(_ *GREConfig, f *fakeGRE, _ *GRESpec) { f.underlayMTU = 1423 }, ErrGREInvalid},
		{"MTU route", func(_ *GREConfig, f *fakeGRE, _ *GRESpec) { f.routeMTU = 1423 }, ErrGREInvalid},
		{"capability", func(c *GREConfig, _ *fakeGRE, _ *GRESpec) {
			c.CanAdmin = func() error { return errors.New("no CAP_NET_ADMIN") }
		}, ErrGREUnsupported},
		{"occupied name", func(_ *GREConfig, f *fakeGRE, _ *GRESpec) { f.other = &greLink{Name: "gre-l3"} }, ErrGREConflict},
		{"foreign table entry", func(_ *GREConfig, f *fakeGRE, _ *GRESpec) {
			f.foreignRoute = &greRoute{Table: json.RawMessage(`"100003"`), Dst: "172.23.197.2", Dev: "awg-l2"}
		}, ErrGREConflict},
		{"foreign policy", func(_ *GREConfig, f *fakeGRE, _ *GRESpec) {
			f.rules = []grePolicyRule{{Table: json.RawMessage("100003")}}
		}, ErrGREConflict},
		{"foreign rule for GRE peer", func(_ *GREConfig, f *fakeGRE, s *GRESpec) {
			f.rules = []grePolicyRule{{Priority: 200, Dst: s.InnerPeer.String(), Table: json.RawMessage("888")}}
		}, ErrGREConflict},
		{"foreign overlapping route", func(_ *GREConfig, f *fakeGRE, _ *GRESpec) {
			f.foreignRoute = &greRoute{Dst: "172.23.0.0/16", Dev: "awg-l2"}
		}, ErrGREConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, fake, spec := greFixture(t)
			tc.change(&cfg, fake, &spec)
			if _, err := newTestGRE(t, cfg).Prepare(t.Context(), 1, spec); !errors.Is(err, tc.want) || fake.mutations != 0 {
				t.Fatalf("error=%v want=%v mutations=%d", err, tc.want, fake.mutations)
			}
			if _, err := os.Stat(cfg.StatePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refusal modified intent: %v", err)
			}
		})
	}
}

func TestGREPartialApplyAndWithdrawRetry(t *testing.T) {
	for _, failure := range []string{"link add", "lost create", "-4 address add", "-4 route add", "link set"} {
		t.Run(failure, func(t *testing.T) {
			cfg, fake, spec := greFixture(t)
			m := newTestGRE(t, cfg)
			fake.failAt, fake.lostCreate = failure, failure == "lost create"
			if _, err := m.Prepare(t.Context(), 1, spec); err == nil || fake.link != nil || fake.route != nil {
				t.Fatalf("partial apply did not close: %v", err)
			}
			fake.failAt, fake.lostCreate = "", false
			m = newTestGRE(t, cfg)
			if _, err := m.Prepare(t.Context(), 1, spec); err != nil {
				t.Fatal(err)
			}
			fake.failAt = "link delete"
			if err := m.Withdraw(t.Context(), spec.LinkID, 2); err == nil || fake.link == nil {
				t.Fatalf("expected retained resource after delete error: %v", err)
			}
			m = newTestGRE(t, cfg)
			if complete, err := m.WithdrawalComplete(spec.LinkID, 1, spec.InnerLocal, spec.InnerPeer); err != nil || complete {
				t.Fatalf("pending withdrawal was reported complete: done=%v err=%v", complete, err)
			}
			if _, err := m.Prepare(t.Context(), 1, spec); !errors.Is(err, ErrGREStale) {
				t.Fatalf("old operation after delete failure: %v", err)
			}
			alias := fake.link.Alias
			fake.link.Alias = "foreign"
			fake.failAt = ""
			if err := m.Withdraw(t.Context(), spec.LinkID, 2); !errors.Is(err, ErrGREConflict) || fake.link == nil {
				t.Fatalf("replacement was touched: %v", err)
			}
			fake.link.Alias = alias
			if err := m.Withdraw(t.Context(), spec.LinkID, 2); err != nil || fake.link != nil {
				t.Fatalf("withdraw retry: %v", err)
			}
			m = newTestGRE(t, cfg)
			if complete, err := m.WithdrawalComplete(spec.LinkID, 1, spec.InnerLocal, spec.InnerPeer); err != nil || !complete {
				t.Fatalf("cleanup receipt did not survive restart: done=%v err=%v", complete, err)
			}
			if complete, err := m.WithdrawalComplete(spec.LinkID, 2, spec.InnerLocal, spec.InnerPeer); err != nil || complete {
				t.Fatalf("same revision cannot release a drawing: done=%v err=%v", complete, err)
			}
			if _, err := m.Prepare(t.Context(), 3, spec); err != nil {
				t.Fatal(err)
			}
			if complete, err := m.WithdrawalComplete(spec.LinkID, 1, spec.InnerLocal, spec.InnerPeer); err != nil || complete {
				t.Fatalf("new GRE drawing could be overwritten using an older receipt: done=%v err=%v", complete, err)
			}
		})
	}
}
