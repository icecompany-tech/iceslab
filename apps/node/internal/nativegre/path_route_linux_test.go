package nativegre

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net/netip"
	"syscall"
	"testing"
)

func TestGREUnderlayRouteLookup(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		proto                              byte
		linkMTU, fibMTU, resolvedMTU, want int
	}{
		{"resolved MTU", syscall.IPPROTO_GRE, 1500, 1480, 1460, 1460},
		{"FIB MTU", syscall.IPPROTO_GRE, 1500, 1420, 1460, 1420},
		{"link MTU", syscall.IPPROTO_GRE, 1410, 1480, 1460, 1410},
		{"generic and no route MTU", 0, 1500, 0, 0, 1500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGREPathFixture(t, tc.proto, tc.linkMTU, tc.fibMTU, tc.resolvedMTU)
			got, err := observeGREUnderlay(t.Context(), r, r.source, r.peer, tc.proto, 7)
			want := Underlay{Interface: 7, Source: r.source, Peer: r.peer, MTU: tc.want}
			if err != nil || got != want || r.lookups != 2 || r.linkReads != 2 {
				t.Fatalf("underlay=%+v, lookups=%d, link reads=%d, err=%v", got, r.lookups, r.linkReads, err)
			}
		})
	}
}

func TestGREUnderlayRouteLookupPreservesUnsupported(t *testing.T) {
	r := newGREPathFixture(t, syscall.IPPROTO_GRE, 1500, 0, 0)
	const seq, port = 2, 12
	code := -int32(syscall.EOPNOTSUPP)
	packet := netlinkGREFixture(syscall.NLMSG_ERROR, 0, seq, port, nlU32(uint32(code)))
	_, _, r.routeErr = parseGREReplies(packet, syscall.RTM_NEWROUTE, false, seq, port)
	got, err := observeGREUnderlay(t.Context(), r, r.source, r.peer, syscall.IPPROTO_GRE, 7)
	if got != (Underlay{}) || !errors.Is(err, syscall.EOPNOTSUPP) || !errors.Is(err, ErrNativeGREUnready) ||
		r.lookups != 1 || r.linkReads != 0 {
		t.Fatalf("unsupported protocol was hidden or retried: %+v, lookups=%d, err=%v", got, r.lookups, err)
	}
}

func TestGREUnderlayRejectsInvalidRouteOrLink(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*grePathFixture)
	}{
		{"multiple route replies", func(r *grePathFixture) { r.fib = append(r.fib, r.fib[0]) }},
		{"no route reply", func(r *grePathFixture) { r.resolved = nil }},
		{"malformed route reply", func(r *grePathFixture) { r.resolved[0] = r.resolved[0][:10] }},
		{"duplicate attribute", func(r *grePathFixture) {
			r.resolved[0] = putGREAttr(r.resolved[0], syscall.RTA_OIF, nlU32(7))
		}},
		{"multipath hidden by resolved hop", func(r *grePathFixture) {
			r.fib[0] = putGREAttr(r.fib[0], syscall.RTA_MULTIPATH, make([]byte, 8))
		}},
		{"external nexthop object", func(r *grePathFixture) {
			r.fib[0] = putGREAttr(r.fib[0], 30, nlU32(9)) // RTA_NH_ID
		}},
		{"encapsulating route", func(r *grePathFixture) {
			r.fib[0] = putGREAttr(r.fib[0], 22, []byte{1}) // RTA_ENCAP
		}},
		{"local route", func(r *grePathFixture) { r.resolved[0][7] = syscall.RTN_LOCAL }},
		{"unreachable route", func(r *grePathFixture) { r.fib[0][7] = syscall.RTN_UNREACHABLE }},
		{"cloned result in place of FIB", func(r *grePathFixture) {
			r.fib[0] = r.resolved[0]
		}},
		{"unexpected route flags", func(r *grePathFixture) {
			binary.NativeEndian.PutUint32(r.resolved[0][8:], 0x00040000) // RTCF_REDIRECTED
		}},
		{"different FIB destination", func(r *grePathFixture) {
			r.fib[0] = replaceGREPathTestAttr(r.t, r.fib[0], syscall.RTA_DST, netip.MustParseAddr("203.0.113.0").AsSlice())
		}},
		{"different resolved source", func(r *grePathFixture) {
			r.resolved[0] = replaceGREPathTestAttr(r.t, r.resolved[0], syscall.RTA_SRC, netip.MustParseAddr("192.0.2.8").AsSlice())
		}},
		{"different preferred source", func(r *grePathFixture) {
			r.resolved[0] = putGREAttr(r.resolved[0], syscall.RTA_PREFSRC, netip.MustParseAddr("192.0.2.8").AsSlice())
		}},
		{"wrong output interface", func(r *grePathFixture) {
			r.resolved[0] = replaceGREPathTestAttr(r.t, r.resolved[0], syscall.RTA_OIF, nlU32(8))
		}},
		{"wrong FIB output interface", func(r *grePathFixture) {
			r.fib[0] = replaceGREPathTestAttr(r.t, r.fib[0], syscall.RTA_OIF, nlU32(8))
		}},
		{"both lookups agree on the wrong interface", func(r *grePathFixture) {
			r.fib[0] = replaceGREPathTestAttr(r.t, r.fib[0], syscall.RTA_OIF, nlU32(8))
			r.resolved[0] = replaceGREPathTestAttr(r.t, r.resolved[0], syscall.RTA_OIF, nlU32(8))
		}},
		{"different routing table", func(r *grePathFixture) {
			r.resolved[0] = replaceGREPathTestAttr(r.t, r.resolved[0], syscall.RTA_TABLE, nlU32(1025))
		}},
		{"unusable gateway", func(r *grePathFixture) {
			r.fib[0] = putGREAttr(r.fib[0], syscall.RTA_GATEWAY, r.source.AsSlice())
		}},
		{"mismatched gateway", func(r *grePathFixture) {
			r.fib[0] = putGREAttr(r.fib[0], syscall.RTA_GATEWAY, netip.MustParseAddr("192.0.2.254").AsSlice())
		}},
		{"wrong echoed protocol", func(r *grePathFixture) {
			r.resolved[0] = putGREAttr(r.resolved[0], greRouteIPProto, []byte{syscall.IPPROTO_UDP})
		}},
		{"malformed route MTU", func(r *grePathFixture) {
			r.resolved[0] = replaceGREPathTestAttr(r.t, r.resolved[0], syscall.RTA_METRICS, putGREAttr(nil, syscall.RTAX_MTU, []byte{1}))
		}},
		{"insufficient route MTU", func(r *grePathFixture) {
			r.fib[0] = replaceGREPathTestAttr(r.t, r.fib[0], syscall.RTA_METRICS, putGREAttr(nil, syscall.RTAX_MTU, nlU32(1307)))
		}},
		{"interface down", func(r *grePathFixture) { r.links[0].flags = 0 }},
		{"loopback interface", func(r *grePathFixture) { r.links[0].flags |= syscall.IFF_LOOPBACK }},
		{"recursive Ethernet tunnel", func(r *grePathFixture) { r.links[0].attrs[syscall.IFLA_LINKINFO] = linkInfo("gretap", nil) }},
		{"different link index", func(r *grePathFixture) { r.links[0].index = 6 }},
		{"MTU changed after source query", func(r *grePathFixture) { r.links[1].attrs[syscall.IFLA_MTU] = nlU32(1420) }},
		{"source not assigned", func(r *grePathFixture) { r.addrs[0].local = r.peer }},
		{"source ambiguous", func(r *grePathFixture) { r.addrs = append(r.addrs, r.addrs[0]) }},
		{"source tentative", func(r *grePathFixture) { r.addrs[0].flags = 0x40 }},
		{"source link scope", func(r *grePathFixture) { r.addrs[0].scope = syscall.RT_SCOPE_LINK }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGREPathFixture(t, syscall.IPPROTO_GRE, 1500, 1480, 1460)
			tc.change(r)
			got, err := observeGREUnderlay(t.Context(), r, r.source, r.peer, r.proto, 7)
			if got != (Underlay{}) || err == nil {
				t.Fatalf("invalid route produced an underlay: %+v, %v", got, err)
			}
		})
	}
}

func TestGREUnderlayRejectsUnsupportedOuterAddresses(t *testing.T) {
	source := netip.MustParseAddr("192.0.2.1")
	for _, value := range []string{"192.0.2.1", "0.0.0.0", "0.1.2.3", "127.0.0.1", "169.254.1.1", "224.0.0.1", "240.0.0.1", "2001:db8::1", "::ffff:192.0.2.2"} {
		peer := netip.MustParseAddr(value)
		for _, read := range []func(context.Context, uint64, netip.Addr, netip.Addr, int) (Underlay, error){readGREUnderlay, readGREGenericUnderlay} {
			if got, err := read(t.Context(), 1, source, peer, 7); got != (Underlay{}) || !errors.Is(err, ErrNativeGREInvalid) {
				t.Fatalf("accepted invalid outer endpoints: %+v, %v", got, err)
			}
		}
	}
}

func TestGREUnderlayRejectsInvalidIfindex(t *testing.T) {
	source, peer := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	indices := []int{0, -1}
	overflow := int64(math.MaxInt32) + 1
	if int64(int(overflow)) == overflow {
		indices = append(indices, int(overflow))
	}
	for _, index := range indices {
		for _, read := range []func(context.Context, uint64, netip.Addr, netip.Addr, int) (Underlay, error){readGREUnderlay, readGREGenericUnderlay} {
			if got, err := read(t.Context(), 1, source, peer, index); got != (Underlay{}) || !errors.Is(err, ErrNativeGREInvalid) {
				t.Fatalf("accepted invalid output ifindex %d: %+v, %v", index, got, err)
			}
		}
	}
}

type grePathFixture struct {
	t                  *testing.T
	source, peer       netip.Addr
	proto              byte
	fib, resolved      [][]byte
	links              []greLinkSnapshot
	addrs              []greAddress
	routeErr           error
	lookups, linkReads int
}

func newGREPathFixture(t *testing.T, proto byte, linkMTU, fibMTU, resolvedMTU int) *grePathFixture {
	t.Helper()
	source, peer := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	link := func() greLinkSnapshot {
		return greLinkSnapshot{index: 7, flags: syscall.IFF_UP, hardware: syscall.ARPHRD_ETHER,
			attrs: map[uint16][]byte{syscall.IFLA_IFNAME: nlText("underlay0"), syscall.IFLA_MTU: nlU32(uint32(linkMTU))}}
	}
	return &grePathFixture{
		t: t, source: source, peer: peer, proto: proto,
		fib:      [][]byte{grePathTestRoute(source, peer, true, fibMTU)},
		resolved: [][]byte{grePathTestRoute(source, peer, false, resolvedMTU)},
		links:    []greLinkSnapshot{link(), link()},
		addrs:    []greAddress{{local: source, peer: source, prefix: 24, scope: syscall.RT_SCOPE_UNIVERSE}},
	}
}

func (f *grePathFixture) route(_ context.Context, request []byte) ([][]byte, error) {
	f.t.Helper()
	f.lookups++
	flags := uint32(greRouteLookupTable)
	rows := f.resolved
	if f.lookups == 1 {
		flags |= greRouteFIBMatch
		rows = f.fib
	}
	if f.lookups > 2 || len(request) < syscall.SizeofRtMsg || request[0] != syscall.AF_INET ||
		request[1] != 32 || request[2] != 32 || binary.NativeEndian.Uint32(request[8:]) != flags {
		f.t.Fatal("unexpected route lookup header")
	}
	attrs, err := parseGREAttrs(request[syscall.SizeofRtMsg:], false)
	if err != nil || !bytes.Equal(attrs[syscall.RTA_SRC], f.source.AsSlice()) || !bytes.Equal(attrs[syscall.RTA_DST], f.peer.AsSlice()) {
		f.t.Fatal("lookup did not pin the source and destination")
	}
	if !netlinkU32(attrs[syscall.RTA_OIF], 7) {
		f.t.Fatal("lookup did not pin the output interface")
	}
	if f.proto == 0 && len(attrs) != 3 || f.proto != 0 && (len(attrs) != 4 || !bytes.Equal(attrs[greRouteIPProto], []byte{f.proto})) {
		f.t.Fatal("lookup did not preserve the selected protocol mode")
	}
	return rows, f.routeErr
}

func (f *grePathFixture) link(_ context.Context, name string, index int) (greLinkSnapshot, error) {
	f.t.Helper()
	if name != "" || index != 7 || f.linkReads >= len(f.links) {
		f.t.Fatal("underlay link query was not pinned to the returned ifindex")
	}
	link := f.links[f.linkReads]
	f.linkReads++
	return link, nil
}

func (f *grePathFixture) addresses(_ context.Context, index int) ([]greAddress, error) {
	f.t.Helper()
	if index != 7 {
		f.t.Fatal("source address query was not pinned to the returned ifindex")
	}
	return f.addrs, nil
}

func grePathTestRoute(source, peer netip.Addr, fib bool, mtu int) []byte {
	raw := make([]byte, syscall.SizeofRtMsg)
	raw[0], raw[1], raw[2], raw[4], raw[7] = syscall.AF_INET, 32, 32, rpdbCompatTable, syscall.RTN_UNICAST
	if fib {
		raw[1], raw[2], raw[6] = 24, 0, syscall.RT_SCOPE_LINK
		peer = netip.PrefixFrom(peer, 24).Masked().Addr()
	} else {
		binary.NativeEndian.PutUint32(raw[8:], syscall.RTM_F_CLONED)
		raw = putGREAttr(raw, syscall.RTA_SRC, source.AsSlice())
		raw = putGREAttr(raw, syscall.RTA_CACHEINFO, make([]byte, 32))
	}
	raw = putGREAttr(raw, syscall.RTA_DST, peer.AsSlice())
	raw = putGREAttr(raw, syscall.RTA_OIF, nlU32(7))
	raw = putGREAttr(raw, syscall.RTA_TABLE, nlU32(1001))
	if mtu != 0 {
		raw = putGREAttr(raw, syscall.RTA_METRICS, putGREAttr(nil, syscall.RTAX_MTU, nlU32(uint32(mtu))))
	}
	return raw
}

func replaceGREPathTestAttr(t *testing.T, row []byte, kind uint16, replacement []byte) []byte {
	t.Helper()
	attrs, err := parseGREAttrs(row[syscall.SizeofRtMsg:], false)
	if err != nil || attrs[kind] == nil {
		t.Fatalf("cannot replace route test attribute %d: %v", kind, err)
	}
	attrs[kind] = replacement
	out := append([]byte(nil), row[:syscall.SizeofRtMsg]...)
	for key, value := range attrs {
		out = putGREAttr(out, key, value)
	}
	return out
}
