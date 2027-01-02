//go:build linux

package nativegre

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"reflect"
	"syscall"
	"testing"
)

func inventoryRouteRow(family byte, table uint32, destination netip.Prefix) []byte {
	body := make([]byte, rpdbHeaderLen)
	shortTable := table
	if table > 255 {
		shortTable = 0
	}
	body[0], body[1], body[4] = family, byte(destination.Bits()), byte(shortTable)
	body[5], body[6], body[7] = rpdbProtocol, syscall.RT_SCOPE_UNIVERSE, syscall.RTN_UNICAST
	attrs := rpdbU32(nil, syscall.RTA_TABLE, table)
	attrs = rpdbAddress(attrs, syscall.RTA_DST, destination)
	return append(body, attrs...)
}

func inventoryRuleRow(family byte, table, priority uint32) []byte {
	body := make([]byte, rpdbHeaderLen)
	shortTable := table
	if table > 255 {
		shortTable = 0
	}
	body[0], body[4], body[7] = family, byte(shortTable), rpdbToTable
	attrs := rpdbU32(nil, rpdbFRATable, table)
	return append(body, rpdbU32(attrs, rpdbFRAPriority, priority)...)
}

func inventoryOwnedUnreachableRow(table uint32, destination netip.Prefix, metric uint32) []byte {
	row := inventoryRouteRow(syscall.AF_INET, table, destination)
	row[7] = syscall.RTN_UNREACHABLE
	return append(row, rpdbU32(nil, syscall.RTA_PRIORITY, metric)...)
}

func inventoryLocalRouteRow(address netip.Addr, ifindex uint32) []byte {
	body := make([]byte, rpdbHeaderLen)
	body[0], body[1], body[4] = syscall.AF_INET, 32, 255
	body[5], body[6], body[7] = syscall.RTPROT_KERNEL, syscall.RT_SCOPE_HOST, syscall.RTN_LOCAL
	attrs := rpdbU32(nil, syscall.RTA_TABLE, 255)
	prefix := netip.PrefixFrom(address, 32)
	attrs = rpdbAddress(attrs, syscall.RTA_DST, prefix)
	attrs = putGREAttr(attrs, syscall.RTA_PREFSRC, address.AsSlice())
	attrs = rpdbU32(attrs, syscall.RTA_OIF, ifindex)
	return append(body, attrs...)
}

func inventoryTerminalRuleRow(family byte, action byte, priority uint32) []byte {
	body := make([]byte, rpdbHeaderLen)
	body[0], body[7] = family, action
	return append(body, rpdbU32(nil, rpdbFRAPriority, priority)...)
}

func TestReadInventoryRoutesCollectsAllFamiliesAndPrefixes(t *testing.T) {
	v4A := netip.MustParsePrefix("10.20.0.0/16")
	v4B := netip.MustParsePrefix("192.0.2.0/24")
	v4Default := netip.MustParsePrefix("0.0.0.0/0")
	v6 := netip.MustParsePrefix("2001:db8::/32")

	part4Routes, err := decodeInventoryRPDBRows([][]byte{
		inventoryRouteRow(syscall.AF_INET, 100, v4A),
		inventoryRouteRow(syscall.AF_INET, 200, v4A), // same occupied prefix, another table
		inventoryRouteRow(syscall.AF_INET, 254, v4B),
		inventoryRouteRow(syscall.AF_INET, 254, v4Default),
	}, syscall.AF_INET, false)
	if err != nil {
		t.Fatal(err)
	}
	part4Rules, err := decodeInventoryRPDBRows([][]byte{
		inventoryRuleRow(syscall.AF_INET, 100, 1000),
		inventoryRuleRow(syscall.AF_INET, 254, 32766),
	}, syscall.AF_INET, true)
	if err != nil {
		t.Fatal(err)
	}
	part6Routes, err := decodeInventoryRPDBRows([][]byte{
		inventoryRouteRow(syscall.AF_INET6, 300, v6),
	}, syscall.AF_INET6, false)
	if err != nil {
		t.Fatal(err)
	}
	part6Rules, err := decodeInventoryRPDBRows([][]byte{
		inventoryRuleRow(syscall.AF_INET6, 300, 2000),
	}, syscall.AF_INET6, true)
	if err != nil {
		t.Fatal(err)
	}

	claims := newInventoryRPDBClaims()
	for _, part := range []inventoryRPDBClaims{part4Routes, part4Rules, part6Routes, part6Rules} {
		for value := range part.tables {
			claims.tables[value] = struct{}{}
		}
		for value := range part.priorities {
			claims.priorities[value] = struct{}{}
		}
		for value := range part.routes {
			claims.routes[value] = struct{}{}
		}
	}
	got := inventoryRPDBResources(claims)
	want := NativeGRELocalResources{
		Routes:     []netip.Prefix{v4A, v4B},
		Tables:     []uint32{100, 200, 254, 300},
		Priorities: []uint32{1000, 2000, 32766},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inventory projection mismatch: routes=%d tables=%d priorities=%d", len(got.Routes), len(got.Tables), len(got.Priorities))
	}
	if got.NodeID != (NativeGRELocalResources{}).NodeID || got.Tunnels != nil || got.Addresses != nil || got.SNAT != nil || got.AssignedSNAT != nil {
		t.Fatal("route inventory populated fields outside its scope")
	}
}

func TestReadInventoryRoutesRejectsUnrepresentableRows(t *testing.T) {
	valid := inventoryRouteRow(syscall.AF_INET, 100, netip.MustParsePrefix("10.20.0.0/16"))
	badPrefix := inventoryRouteRow(syscall.AF_INET, 100, netip.MustParsePrefix("10.20.0.1/32"))
	badPrefix[1] = 24
	badTable := inventoryRouteRow(syscall.AF_INET, 0, netip.MustParsePrefix("10.20.0.0/16"))
	badIPv6 := inventoryRouteRow(syscall.AF_INET6, 300, netip.MustParsePrefix("2001:db8::/32"))
	badIPv6 = badIPv6[:rpdbHeaderLen]
	badIPv6 = append(badIPv6, putGREAttr(nil, syscall.RTA_DST, []byte{1, 2, 3})...)

	for _, tc := range []struct {
		name string
		row  []byte
		fam  byte
		rule bool
	}{
		{name: "short", row: valid[:rpdbHeaderLen-1], fam: syscall.AF_INET},
		{name: "noncanonical prefix", row: badPrefix, fam: syscall.AF_INET},
		{name: "zero table", row: badTable, fam: syscall.AF_INET},
		{name: "wrong family", row: valid, fam: syscall.AF_INET6},
		{name: "bad IPv6 destination", row: badIPv6, fam: syscall.AF_INET6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeInventoryRPDBRows([][]byte{tc.row}, tc.fam, tc.rule)
			if err == nil || !errors.Is(err, ErrNativeGREConflict) || !reflect.DeepEqual(got, inventoryRPDBClaims{}) {
				t.Fatalf("row accepted or partial claims returned: err=%v", err)
			}
		})
	}
}

func TestReadInventoryRoutesRejectsDuplicateAttributes(t *testing.T) {
	row := inventoryRouteRow(syscall.AF_INET, 100, netip.MustParsePrefix("10.20.0.0/16"))
	row = append(row, rpdbU32(nil, syscall.RTA_TABLE, 100)...)
	got, err := decodeInventoryRPDBRows([][]byte{row}, syscall.AF_INET, false)
	if err == nil || !errors.Is(err, ErrNativeGREConflict) || !reflect.DeepEqual(got, inventoryRPDBClaims{}) {
		t.Fatalf("duplicate attribute accepted or partial claims returned: err=%v", err)
	}
}

func TestReadInventoryRoutesCollectsTerminalZeroTablePriorities(t *testing.T) {
	rows := [][]byte{
		inventoryTerminalRuleRow(syscall.AF_INET, inventoryRPDBActionBlackhole, 10),
		inventoryTerminalRuleRow(syscall.AF_INET6, inventoryRPDBActionUnreachable, 20),
		inventoryTerminalRuleRow(syscall.AF_INET, inventoryRPDBActionProhibit, 30),
	}
	claims := newInventoryRPDBClaims()
	for _, family := range []byte{syscall.AF_INET, syscall.AF_INET6} {
		var selected [][]byte
		for _, row := range rows {
			if row[0] == family {
				selected = append(selected, row)
			}
		}
		part, err := decodeInventoryRPDBRows(selected, family, true)
		if err != nil {
			t.Fatal(err)
		}
		for priority := range part.priorities {
			claims.priorities[priority] = struct{}{}
		}
		for table := range part.tables {
			claims.tables[table] = struct{}{}
		}
	}
	got := inventoryRPDBResources(claims)
	if !reflect.DeepEqual(got.Priorities, []uint32{10, 20, 30}) || len(got.Tables) != 0 {
		t.Fatalf("terminal rules were projected incorrectly: priorities=%v tables=%v", got.Priorities, got.Tables)
	}
}

func TestReadInventoryRoutesRejectsZeroTableLookupRule(t *testing.T) {
	row := inventoryRuleRow(syscall.AF_INET, 0, 100)
	got, err := decodeInventoryRPDBRows([][]byte{row}, syscall.AF_INET, true)
	if err == nil || !errors.Is(err, ErrNativeGREConflict) || !reflect.DeepEqual(got, inventoryRPDBClaims{}) {
		t.Fatalf("zero-table lookup rule accepted or partial claims returned: err=%v", err)
	}
}

func TestReadInventoryRoutesRejectsTerminalRuleWithoutPriority(t *testing.T) {
	row := make([]byte, rpdbHeaderLen)
	row[0], row[7] = syscall.AF_INET, inventoryRPDBActionBlackhole
	got, err := decodeInventoryRPDBRows([][]byte{row}, syscall.AF_INET, true)
	if err == nil || !errors.Is(err, ErrNativeGREConflict) || !reflect.DeepEqual(got, inventoryRPDBClaims{}) {
		t.Fatalf("terminal rule without priority accepted or partial claims returned: err=%v", err)
	}
}

func TestReadPartitionRoutesSeparatesOwnerAndForeignClaims(t *testing.T) {
	ownedPrefix := netip.MustParsePrefix("10.20.0.0/16")
	localAddress := netip.MustParseAddr("10.80.0.0")
	owned := routeRPDBObject(Route{Table: 100, Destination: ownedPrefix, Kind: UnreachableRoute, Metric: 10}, 0)
	owner := inventoryOwner{
		drawing: Drawing{Netlink: NetlinkPlan{Tunnel: Tunnel{LocalInner: netip.PrefixFrom(localAddress, 31)}}},
		index:   42,
		objects: map[rpdbObject]struct{}{owned: {}},
	}
	partition, err := newInventoryRoutePartition([]inventoryOwner{owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := partition.consume([][]byte{
		inventoryOwnedUnreachableRow(100, ownedPrefix, 10),
		inventoryRouteRow(syscall.AF_INET, 100, ownedPrefix),
		inventoryLocalRouteRow(localAddress, 42),
	}, syscall.AF_INET, false); err != nil {
		t.Fatal(err)
	}
	got, err := partition.result()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got[1].Routes, []netip.Prefix{ownedPrefix, netip.PrefixFrom(localAddress, 32)}) ||
		!reflect.DeepEqual(got[1].Tables, []uint32{100}) ||
		!reflect.DeepEqual(got[0].Routes, []netip.Prefix{ownedPrefix}) ||
		!reflect.DeepEqual(got[0].Tables, []uint32{100, 255}) {
		t.Fatalf("owner/foreign partition mismatch: ownerRoutes=%v ownerTables=%v foreignRoutes=%v foreignTables=%v", got[1].Routes, got[1].Tables, got[0].Routes, got[0].Tables)
	}
}

func TestReadPartitionRoutesRequiresEveryOwnerACKAndLocalAddress(t *testing.T) {
	ownedPrefix := netip.MustParsePrefix("10.20.0.0/16")
	owned := routeRPDBObject(Route{Table: 100, Destination: ownedPrefix, Kind: UnreachableRoute, Metric: 10}, 0)
	owner := inventoryOwner{
		drawing: Drawing{Netlink: NetlinkPlan{Tunnel: Tunnel{LocalInner: netip.MustParsePrefix("10.80.0.0/31")}}},
		index:   42,
		objects: map[rpdbObject]struct{}{owned: {}},
	}
	partition, err := newInventoryRoutePartition([]inventoryOwner{owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := partition.consume([][]byte{inventoryOwnedUnreachableRow(100, ownedPrefix, 10)}, syscall.AF_INET, false); err != nil {
		t.Fatal(err)
	}
	if _, err := partition.result(); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatal("missing local /32 or owner ACK was accepted")
	}

	partition, err = newInventoryRoutePartition([]inventoryOwner{owner})
	if err != nil {
		t.Fatal(err)
	}
	rows := [][]byte{inventoryOwnedUnreachableRow(100, ownedPrefix, 10), inventoryLocalRouteRow(netip.MustParseAddr("10.80.0.0"), 42)}
	if err := partition.consume(rows, syscall.AF_INET, false); err != nil {
		t.Fatal(err)
	}
	if err := partition.consume([][]byte{rows[0]}, syscall.AF_INET, false); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatal("duplicate acknowledged owner object was accepted")
	}
}

func TestInventoryLocalRouteRequiresExactKernelShape(t *testing.T) {
	base := inventoryLocalRouteRow(netip.MustParseAddr("10.80.0.0"), 42)
	missing := append(append([]byte(nil), base[:rpdbHeaderLen]...), base[rpdbHeaderLen+8:]...)
	if _, _, local, err := inventoryLocalRoute(missing, syscall.AF_INET); err != nil || local {
		t.Fatal("missing RTA_TABLE accepted")
	}
	for _, tc := range []struct {
		name   string
		mutate func([]byte)
	}{
		{name: "missing short table", mutate: func(row []byte) { row[4] = 0 }},
		{name: "wrong protocol", mutate: func(row []byte) { row[5] = rpdbProtocol }},
		{name: "wrong scope", mutate: func(row []byte) { row[6] = syscall.RT_SCOPE_UNIVERSE }},
		{name: "route flags", mutate: func(row []byte) { binary.NativeEndian.PutUint32(row[8:], 1) }},
		{name: "different preferred source", mutate: func(row []byte) { row[32] ^= 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := append([]byte(nil), base...)
			tc.mutate(row)
			if _, _, local, err := inventoryLocalRoute(row, syscall.AF_INET); err != nil || local {
				t.Fatalf("non-exact local route accepted: local=%v err=%v", local, err)
			}
		})
	}
}
