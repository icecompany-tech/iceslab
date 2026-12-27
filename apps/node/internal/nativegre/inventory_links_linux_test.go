package nativegre

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"reflect"
	"syscall"
	"testing"
)

func TestLinuxInventoryLinksIPv4Claims(t *testing.T) {
	const up = syscall.IFF_UP
	gre := inventoryGRETestParams("192.0.2.10", "192.0.2.20", 7, 13)
	unkeyed := inventoryGRETestParams("192.0.2.10", "192.0.2.21", 0, 0)
	fallback := inventoryGRETestParams("0.0.0.0", "0.0.0.0", 0, 0)
	links := [][]byte{
		inventoryLinkTestRow(1, syscall.ARPHRD_LOOPBACK, up|syscall.IFF_LOOPBACK, "lo", "", nil),
		inventoryLinkTestRow(2, syscall.ARPHRD_ETHER, up, "uplink", "veth", nil),
		inventoryLinkTestRow(3, syscall.ARPHRD_ETHER, 0, "offline", "", nil),
		inventoryLinkTestRow(4, syscall.ARPHRD_IPGRE, 0, "gre-test", "gre", gre),
		inventoryLinkTestRow(5, syscall.ARPHRD_IPGRE, up, "gre-plain", "gre", unkeyed),
		inventoryLinkTestRow(6, syscall.ARPHRD_IPGRE, 0, "gre0", "gre", fallback),
		inventoryLinkTestRow(7, syscall.ARPHRD_ETHER, 0, "gretap0", "gretap", fallback),
		inventoryLinkTestRow(8, syscall.ARPHRD_ETHER, 0, "erspan0", "erspan", fallback),
		inventoryLinkTestRow(9, syscall.ARPHRD_ETHER, up, "nocarr", "", nil),
	}
	links[1] = putGREAttr(links[1], iflaLinkNetNSID, nlU32(3))
	links[8] = putGREAttr(links[8], syscall.IFLA_OPERSTATE, []byte{2})
	addrs := [][]byte{
		inventoryAddressTestRow(1, "127.0.0.1", "", syscall.RT_SCOPE_HOST, 0),
		inventoryAddressTestRow(2, "192.0.2.1", "", 0, 0),
		inventoryAddressTestRow(2, "192.0.2.5", "", 0, 0),
		inventoryAddressTestRow(2, "192.0.2.6", "", 0, ifaUnusable),
		inventoryAddressTestRow(2, "192.0.2.10", "192.0.2.11", 0, 0),
		inventoryAddressTestRow(2, "240.0.0.1", "", 0, 0),
		inventoryAddressTestRow(2, "169.254.1.1", "", syscall.RT_SCOPE_LINK, 0),
		inventoryAddressTestRow(3, "192.0.2.4", "", 0, 0),
		inventoryAddressTestRow(3, "192.0.2.5", "", 0, 0),
		inventoryAddressTestRow(9, "192.0.2.9", "", 0, 0),
	}
	got, err := readInventoryLinkDumps(t.Context(), inventoryTestDumps(t, links, addrs, 0))
	want := NativeGRELocalResources{
		Addresses: []netip.Addr{
			netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("169.254.1.1"), netip.MustParseAddr("192.0.2.1"),
			netip.MustParseAddr("192.0.2.4"), netip.MustParseAddr("192.0.2.5"), netip.MustParseAddr("192.0.2.6"),
			netip.MustParseAddr("192.0.2.9"), netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("240.0.0.1"),
		},
		AssignedSNAT: []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.10")},
		Tunnels: []NativeGRETunnelClaim{
			{LocalOuter: netip.MustParseAddr("192.0.2.10"), RemoteOuter: netip.MustParseAddr("192.0.2.20"), Key: 7},
			{LocalOuter: netip.MustParseAddr("192.0.2.10"), RemoteOuter: netip.MustParseAddr("192.0.2.20"), Key: 13},
			{LocalOuter: netip.MustParseAddr("192.0.2.10"), RemoteOuter: netip.MustParseAddr("192.0.2.21"), Key: 0},
		},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected link inventory: %+v (error: %v)", got, err)
	}
	empty, err := readInventoryLinkDumps(t.Context(), inventoryTestDumps(t, nil, nil, 0))
	if err != nil || !reflect.DeepEqual(empty, NativeGRELocalResources{
		Addresses: []netip.Addr{}, AssignedSNAT: []netip.Addr{}, Tunnels: []NativeGRETunnelClaim{},
	}) {
		t.Fatalf("empty link inventory is not explicit: %+v, %v", empty, err)
	}
}

func TestLinuxInventoryLinksRejectsIncompleteOrWildcard(t *testing.T) {
	eth := inventoryLinkTestRow(1, syscall.ARPHRD_ETHER, syscall.IFF_UP, "uplink", "", nil)
	addr := inventoryAddressTestRow(1, "192.0.2.1", "", 0, 0)
	fallback := inventoryGRETestParams("0.0.0.0", "0.0.0.0", 0, 0)
	gre := func(name string, flags uint32, params []byte) []byte {
		return inventoryLinkTestRow(2, syscall.ARPHRD_IPGRE, flags, name, "gre", params)
	}
	exact := inventoryGRETestParams("192.0.2.10", "192.0.2.20", 7, 7)
	strayAddress := inventoryAddressTestRow(2, "192.0.2.2", "", 0, 0)
	for _, tc := range []struct {
		name          string
		link, address []byte
		interrupted   uint16
	}{
		{name: "up fallback", link: gre("gre0", syscall.IFF_UP, fallback)},
		{name: "renamed wildcard", link: gre("not-gre0", 0, fallback)},
		{name: "one wildcard endpoint", link: gre("gre0", 0, inventoryGRETestParams("192.0.2.10", "0.0.0.0", 0, 0))},
		{name: "fallback with IPv4", link: gre("gre0", 0, fallback), address: strayAddress},
		{name: "fallback with alias", link: putGREAttr(gre("gre0", 0, fallback), syscall.IFLA_IFALIAS, []byte("owned\x00"))},
		{name: "fallback with bound device", link: putGREAttr(gre("gre0", 0, fallback), syscall.IFLA_LINK, nlU32(1))},
		{name: "metadata wildcard", link: gre("gre0", 0, putGREAttr(fallback, greCollectMetadata, nil))},
		{name: "metadata with fixed endpoints", link: gre("gre-test", 0, putGREAttr(exact, greCollectMetadata, nil))},
		{name: "duplicate GRE attribute", link: gre("gre-test", 0, putGREAttr(exact, greIKey, []byte{1}))},
		{name: "missing GRE kind", link: inventoryLinkTestRow(2, syscall.ARPHRD_IPGRE, 0, "gre-test", "", nil)},
		{name: "truncated link row", link: []byte{1}},
		{name: "duplicate link index", link: eth},
		{name: "duplicate link name", link: inventoryLinkTestRow(2, syscall.ARPHRD_ETHER, 0, "uplink", "", nil)},
		{name: "orphan address", address: strayAddress},
		{name: "unspecified address", address: inventoryAddressTestRow(1, "0.0.0.0", "", 0, 0)},
		{name: "truncated address row", address: []byte{1}},
		{name: "interrupted links", interrupted: syscall.RTM_GETLINK},
		{name: "interrupted addresses", link: gre("gre-test", 0, exact), interrupted: syscall.RTM_GETADDR},
	} {
		t.Run(tc.name, func(t *testing.T) {
			links, addrs := [][]byte{eth}, [][]byte{addr}
			if tc.link != nil {
				links = append(links, tc.link)
			}
			if tc.address != nil {
				addrs = append(addrs, tc.address)
			}
			got, err := readInventoryLinkDumps(t.Context(), inventoryTestDumps(t, links, addrs, tc.interrupted))
			if err == nil || !reflect.DeepEqual(got, NativeGRELocalResources{}) {
				t.Fatalf("partial or ambiguous dump was returned: %+v (error: %v)", got, err)
			}
		})
	}
}

func inventoryGRETestParams(local, remote string, in, out uint32) []byte {
	params := putGREAttr(nil, greLocal, netip.MustParseAddr(local).AsSlice())
	params = putGREAttr(params, greRemote, netip.MustParseAddr(remote).AsSlice())
	for _, direction := range []struct {
		flags, key uint16
		value      uint32
	}{{greIFlags, greIKey, in}, {greOFlags, greOKey, out}} {
		var flags uint16
		if direction.value != 0 {
			flags = greWireKey
		}
		params = putGREAttr(params, direction.flags, binary.BigEndian.AppendUint16(nil, flags))
		params = putGREAttr(params, direction.key, binary.BigEndian.AppendUint32(nil, direction.value))
	}
	params = putGREAttr(params, greLink, nlU32(0))
	return putGREAttr(params, grePMTUDisc, []byte{1})
}

func inventoryLinkTestRow(index uint32, hardware uint16, flags uint32, name, kind string, params []byte) []byte {
	raw := make([]byte, syscall.SizeofIfInfomsg)
	binary.NativeEndian.PutUint16(raw[2:], hardware)
	binary.NativeEndian.PutUint32(raw[4:], index)
	binary.NativeEndian.PutUint32(raw[8:], flags)
	raw = putGREAttr(raw, syscall.IFLA_IFNAME, append([]byte(name), 0))
	if kind != "" {
		info := putGREAttr(nil, iflaInfoKind, append([]byte(kind), 0))
		info = putGREAttr(info, iflaInfoData, params)
		raw = putGREAttr(raw, syscall.IFLA_LINKINFO, info)
	}
	return raw
}

func inventoryAddressTestRow(index uint32, local, peer string, scope, flags byte) []byte {
	raw := make([]byte, syscall.SizeofIfAddrmsg)
	raw[0], raw[1], raw[2], raw[3] = syscall.AF_INET, 24, flags, scope
	binary.NativeEndian.PutUint32(raw[4:], index)
	if peer == "" {
		peer = local
	}
	raw = putGREAttr(raw, syscall.IFA_ADDRESS, netip.MustParseAddr(peer).AsSlice())
	return putGREAttr(raw, syscall.IFA_LOCAL, netip.MustParseAddr(local).AsSlice())
}

func inventoryTestDumps(t *testing.T, links, addrs [][]byte, interrupted uint16) func(context.Context, uint16, uint16, []byte) ([][]byte, error) {
	t.Helper()
	return func(_ context.Context, request, reply uint16, body []byte) ([][]byte, error) {
		const seq, port = 4, 17
		var rows [][]byte
		switch request {
		case syscall.RTM_GETLINK:
			if reply != syscall.RTM_NEWLINK || len(body) != syscall.SizeofIfInfomsg || body[0] != syscall.AF_UNSPEC {
				t.Fatal("expected full link dump")
			}
			rows = links
		case syscall.RTM_GETADDR:
			if reply != syscall.RTM_NEWADDR || len(body) != syscall.SizeofIfAddrmsg || body[0] != syscall.AF_INET ||
				binary.NativeEndian.Uint32(body[4:]) != 0 {
				t.Fatal("expected full IPv4 address dump")
			}
			rows = addrs
		default:
			t.Fatal("unexpected inventory request")
		}
		var packet []byte
		for _, row := range rows {
			packet = append(packet, netlinkGREFixture(reply, syscall.NLM_F_MULTI, seq, port, row)...)
		}
		flags := uint16(syscall.NLM_F_MULTI)
		if request == interrupted {
			flags |= netlinkDumpIntr
		}
		packet = append(packet, netlinkGREFixture(syscall.NLMSG_DONE, flags, seq, port, nlU32(0))...)
		result, done, err := parseGREReplies(packet, reply, true, seq, port)
		if err == nil && !done {
			err = fmt.Errorf("synthetic multipart dump did not finish")
		}
		return result, err
	}
}
