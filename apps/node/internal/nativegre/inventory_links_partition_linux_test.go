package nativegre

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"reflect"
	"syscall"
	"testing"
)

func TestLinuxPartitionLinksKeepsForeignCollisions(t *testing.T) {
	first := testInventoryPartitionOwner(t, 17, testID(80), netip.MustParsePrefix("10.80.0.0/31"), 41)
	second := testInventoryPartitionOwner(t, 19, testID(81), netip.MustParsePrefix("10.90.0.0/31"), 42)
	tunnel := first.drawing.Netlink.Tunnel
	local, remote := tunnel.LocalOuter, tunnel.RemoteOuter
	foreign := inventoryLinkTestRow(18, syscall.ARPHRD_IPGRE, syscall.IFF_UP, "foreign", "gre",
		inventoryGRETestParams(local.String(), remote.String(), 7, tunnel.Key))
	foreign = putGREAttr(foreign, syscall.IFLA_IFALIAS, nlText(first.alias))
	links := [][]byte{
		testInventoryPartitionLink(first, tunnel.Name, syscall.IFF_UP|syscall.IFF_POINTOPOINT, first.alias, nil),
		testInventoryPartitionLink(second, second.drawing.Netlink.Tunnel.Name, syscall.IFF_UP|syscall.IFF_POINTOPOINT, second.alias, nil),
		foreign,
		inventoryLinkTestRow(20, syscall.ARPHRD_ETHER, 0, "offline", "", nil),
		inventoryLinkTestRow(21, syscall.ARPHRD_ETHER, syscall.IFF_UP, "uplink", "veth", nil),
		inventoryLinkTestRow(22, syscall.ARPHRD_ETHER, syscall.IFF_UP, "eth-tunnel", "gretap", nil),
	}
	duplicate := tunnel.LocalInner.Addr().String()
	addresses := [][]byte{
		testInventoryPartitionAddress(first),
		testInventoryPartitionAddress(second),
		inventoryAddressTestRow(18, "203.0.113.1", "", 0, 0),
		inventoryAddressTestRow(20, duplicate, "", 0, 0),
		inventoryAddressTestRow(21, "192.0.2.51", "", 0, 0),
		inventoryAddressTestRow(21, "192.0.2.52", "", 0, 0),
		inventoryAddressTestRow(20, "192.0.2.52", "", 0, 0),
		inventoryAddressTestRow(22, "192.0.2.53", "", 0, 0),
	}
	result, err := readPartitionLinkDumps(t.Context(), inventoryTestDumps(t, links, addresses, 0), []inventoryOwner{second, first})
	if err != nil {
		t.Fatal(err)
	}
	wantOwner := func(o inventoryOwner) NativeGRELocalResources {
		tun := o.drawing.Netlink.Tunnel
		return NativeGRELocalResources{
			Addresses:    []netip.Addr{tun.LocalInner.Addr()},
			Tunnels:      []NativeGRETunnelClaim{{LocalOuter: tun.LocalOuter, RemoteOuter: tun.RemoteOuter, Key: tun.Key}},
			AssignedSNAT: []netip.Addr{},
		}
	}
	want := []NativeGRELocalResources{
		{
			Addresses: []netip.Addr{
				netip.MustParseAddr(duplicate), netip.MustParseAddr("192.0.2.51"), netip.MustParseAddr("192.0.2.52"),
				netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("203.0.113.1"),
			},
			Tunnels: []NativeGRETunnelClaim{
				{LocalOuter: local, RemoteOuter: remote, Key: 7},
				{LocalOuter: local, RemoteOuter: remote, Key: tunnel.Key},
			},
			AssignedSNAT: []netip.Addr{netip.MustParseAddr("192.0.2.51")},
		},
		wantOwner(second), wantOwner(first),
	}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("partition lost provenance or changed owner order: %+v", result)
	}
}

func TestLinuxPartitionLinksRejectsOwnerMismatch(t *testing.T) {
	owner := testInventoryPartitionOwner(t, 17, testID(80), netip.MustParsePrefix("10.80.0.0/31"), 41)
	tunnel := owner.drawing.Netlink.Tunnel
	const up = syscall.IFF_UP | syscall.IFF_POINTOPOINT
	addr := testInventoryPartitionAddress(owner)
	link := testInventoryPartitionLink(owner, tunnel.Name, up, owner.alias, nil)
	wrongPrefix := testInventoryPartitionAddress(owner)
	wrongPrefix[1] = 32
	noPrefixRouteFlag := inventoryAddressTestRow(uint32(owner.index), tunnel.LocalInner.Addr().String(), "", 0, ifaPermanent)
	noPrefixRouteFlag[1] = 31

	for _, tc := range []struct {
		name   string
		links  [][]byte
		addrs  [][]byte
		owners []inventoryOwner
	}{
		{name: "missing link"},
		{name: "missing address", links: [][]byte{link}},
		{name: "changed alias", links: [][]byte{testInventoryPartitionLink(owner, tunnel.Name, up, "foreign", nil)}, addrs: [][]byte{addr}},
		{name: "same index different name", links: [][]byte{testInventoryPartitionLink(owner, "replacement", up, owner.alias, nil)}, addrs: [][]byte{addr}},
		{name: "down", links: [][]byte{testInventoryPartitionLink(owner, tunnel.Name, syscall.IFF_POINTOPOINT, owner.alias, nil)}, addrs: [][]byte{addr}},
		{name: "changed output key", links: [][]byte{testInventoryPartitionLink(owner, tunnel.Name, up, owner.alias,
			map[uint16][]byte{greOKey: binary.BigEndian.AppendUint32(nil, tunnel.Key+1)})}, addrs: [][]byte{addr}},
		{name: "changed prefix", links: [][]byte{link}, addrs: [][]byte{wrongPrefix}},
		{name: "missing noprefixroute", links: [][]byte{link}, addrs: [][]byte{noPrefixRouteFlag}},
		{name: "extra address row", links: [][]byte{link}, addrs: [][]byte{addr, addr}},
		{name: "duplicate expected index", links: [][]byte{link}, addrs: [][]byte{addr}, owners: []inventoryOwner{owner, owner}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owners := tc.owners
			if owners == nil {
				owners = []inventoryOwner{owner}
			}
			result, err := readPartitionLinkDumps(t.Context(), inventoryTestDumps(t, tc.links, tc.addrs, 0), owners)
			if result != nil || !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("invalid owner yielded a partial partition: %+v, %v", result, err)
			}
		})
	}
}

func TestLinuxPartitionLinksRejectsReusedIndexDuringDump(t *testing.T) {
	owner := testInventoryPartitionOwner(t, 17, testID(80), netip.MustParsePrefix("10.80.0.0/31"), 41)
	tunnel := owner.drawing.Netlink.Tunnel
	const up = syscall.IFF_UP | syscall.IFF_POINTOPOINT
	first := [][]byte{testInventoryPartitionLink(owner, tunnel.Name, up, owner.alias, nil)}
	addrs := [][]byte{testInventoryPartitionAddress(owner)}
	for _, tc := range []struct {
		name string
		row  []byte
	}{
		{name: "renamed", row: testInventoryPartitionLink(owner, "replacement", up, owner.alias, nil)},
		{name: "retagged", row: testInventoryPartitionLink(owner, tunnel.Name, up, "new-owner", nil)},
		{name: "down", row: testInventoryPartitionLink(owner, tunnel.Name, syscall.IFF_POINTOPOINT, owner.alias, nil)},
		{name: "changed input key", row: testInventoryPartitionLink(owner, tunnel.Name, up, owner.alias,
			map[uint16][]byte{greIKey: binary.BigEndian.AppendUint32(nil, tunnel.Key+1)})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			linkDumps := 0
			dump := func(ctx context.Context, request, reply uint16, body []byte) ([][]byte, error) {
				if request == syscall.RTM_GETLINK {
					linkDumps++
					if linkDumps == 2 {
						return inventoryTestDumps(t, [][]byte{tc.row}, nil, 0)(ctx, request, reply, body)
					}
				}
				return inventoryTestDumps(t, first, addrs, 0)(ctx, request, reply, body)
			}
			result, err := readPartitionLinkDumps(t.Context(), dump, []inventoryOwner{owner})
			if linkDumps != 2 || result != nil || !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("unstable link yielded a partial partition: dumps=%d, result=%+v, error=%v", linkDumps, result, err)
			}
		})
	}
}

func testInventoryPartitionOwner(t *testing.T, index int, linkID [16]byte, inner netip.Prefix, key uint32) inventoryOwner {
	t.Helper()
	_, id, owner, tunnel := ownerFixture(t)
	owner.LinkID = linkID
	tunnel.Name = tunnelName(owner.LinkID)
	tunnel.LocalInner = inner
	tunnel.RemoteInner = inner.Addr().Next()
	tunnel.Key = key
	alias, err := GRETunnelAlias(id, owner, tunnel)
	if err != nil {
		t.Fatal(err)
	}
	return inventoryOwner{
		drawing: Drawing{Netlink: NetlinkPlan{Owner: owner, Tunnel: tunnel}},
		phase:   Prepared, index: index, alias: alias,
	}
}

func testInventoryPartitionLink(owner inventoryOwner, name string, flags uint32, alias string, params map[uint16][]byte) []byte {
	tunnel := owner.drawing.Netlink.Tunnel
	row := inventoryLinkTestRow(uint32(owner.index), syscall.ARPHRD_IPGRE, flags, name, "gre", greParams(tunnel, params))
	row = putGREAttr(row, syscall.IFLA_MTU, nlU32(uint32(tunnel.MTU)))
	return putGREAttr(row, syscall.IFLA_IFALIAS, nlText(alias))
}

func testInventoryPartitionAddress(owner inventoryOwner) []byte {
	tunnel := owner.drawing.Netlink.Tunnel
	row := inventoryAddressTestRow(uint32(owner.index), tunnel.LocalInner.Addr().String(), "", syscall.RT_SCOPE_UNIVERSE, ifaPermanent)
	row[1] = 31
	return putGREAttr(row, ifaFlags, nlU32(ifaPermanent|ifaNoPrefixRoute))
}
