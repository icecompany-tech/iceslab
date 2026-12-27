package awgports

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"syscall"
	"testing"
)

func TestLocalPortSocketConflicts(t *testing.T) {
	local := netip.MustParseAddr("192.0.2.10")
	for _, tc := range []struct {
		name, address string
		family, state byte
		port          uint16
		v6Only        []byte
		conflict      bool
	}{
		{name: "TCP listener", address: "192.0.2.10", family: syscall.AF_INET, state: 10, port: 8080, conflict: true},
		{name: "TCP bound inactive", address: "192.0.2.10", family: syscall.AF_INET, state: tcpBoundInactive, port: 8081, conflict: true},
		{name: "connected socket", address: "192.0.2.10", family: syscall.AF_INET, state: 1, port: 8080, conflict: true},
		{name: "bound unconnected UDP", address: "192.0.2.10", family: syscall.AF_INET, state: 7, port: 8081, conflict: true},
		{name: "IPv4 wildcard", address: "0.0.0.0", family: syscall.AF_INET, state: 7, port: 8081, conflict: true},
		{name: "different IPv4", address: "192.0.2.11", family: syscall.AF_INET, state: 10, port: 8080},
		{name: "unbound port", address: "0.0.0.0", family: syscall.AF_INET, state: 7},
		{name: "port outside requested range", address: "0.0.0.0", family: syscall.AF_INET, state: 10, port: 8082},
		{name: "mapped IPv4", address: "::ffff:192.0.2.10", family: syscall.AF_INET6, state: 1, port: 8080, conflict: true},
		{name: "mapped other IPv4", address: "::ffff:192.0.2.11", family: syscall.AF_INET6, state: 1, port: 8080},
		{name: "IPv6 wildcard with unknown mode", address: "::", family: syscall.AF_INET6, state: 7, port: 8080, conflict: true},
		{name: "IPv6 wildcard dual stack", address: "::", family: syscall.AF_INET6, state: 10, port: 8080, v6Only: []byte{0}, conflict: true},
		{name: "IPv6 wildcard v6 only", address: "::", family: syscall.AF_INET6, state: 10, port: 8080, v6Only: []byte{1}},
		{name: "native IPv6 bind", address: "2001:db8::1", family: syscall.AF_INET6, state: 7, port: 8080},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := portQuery{local: local, first: 8080, last: 8081}
			row := fakeSocketRow(tc.family, tc.state, tc.port, tc.address)
			if tc.v6Only != nil {
				row = addTestDiagAttr(row, inetDiagSKV6Only, tc.v6Only)
			}
			got, err := socketRowConflicts(row, tc.family, query)
			if err != nil || got != tc.conflict {
				t.Fatalf("unexpected conflict outcome: %t, %v", got, err)
			}
		})
	}
}

func TestTCPListenConflictDoesNotRequireBoundInactiveSupport(t *testing.T) {
	const seq, pid = 1, 25
	query := portQuery{local: netip.MustParseAddr("192.0.2.10"), protocol: syscall.IPPROTO_TCP, first: 8080, last: 8080}
	for _, tc := range []struct {
		name, address string
		complete      bool
		supported     bool
		want          error
		featureReads  int
	}{
		{name: "known listener without bound-inactive support", address: "192.0.2.10", complete: true, want: ErrPortConflict},
		{name: "different IPv4 without bound-inactive support", address: "192.0.2.11", complete: true, want: errTCPBoundInactiveUnavailable, featureReads: 1},
		{name: "different IPv4 with bound-inactive support", address: "192.0.2.11", complete: true, supported: true, featureReads: 1},
		{name: "interrupted scan remains distinct", address: "192.0.2.10", want: ErrPortCheckUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stateListen = 10
			row := fakeSocketRow(syscall.AF_INET, stateListen, 8080, tc.address)
			packet := fakeDiagMessage(sockDiagByFamily, syscall.NLM_F_MULTI, seq, pid, row)
			flags := uint16(syscall.NLM_F_MULTI)
			if !tc.complete {
				flags |= netlinkDumpIntr
			}
			packet = append(packet, fakeDiagMessage(syscall.NLMSG_DONE, flags, seq, pid, nil)...)
			featureReads := 0
			err := inspectLocalPorts(t.Context(), 7, func() (uint64, error) { return 7, nil }, func(ctx context.Context) (bool, error) {
				return scanLocalPorts(ctx, query, func(_ context.Context, request portQuery) (bool, error) {
					_, conflict, err := parseSocketDumpPacket(packet, seq, pid, syscall.AF_INET, request)
					return conflict, err
				}, func() bool {
					featureReads++
					return tc.supported
				})
			})
			if err != tc.want || featureReads != tc.featureReads {
				t.Fatalf("got %v and %d feature checks, want %v and %d feature checks", err, featureReads, tc.want, tc.featureReads)
			}
		})
	}
}

func TestLocalPortDumpRejectsIncompleteData(t *testing.T) {
	const seq, port = 11, 22
	const multi = syscall.NLM_F_MULTI
	query := portQuery{local: netip.MustParseAddr("192.0.2.10"), first: 8080, last: 8080}
	row := fakeSocketRow(syscall.AF_INET, 7, 8080, "0.0.0.0")
	packet := fakeDiagMessage(sockDiagByFamily, multi, seq, port, row)
	if done, occupied, err := parseSocketDumpPacket(packet, seq, port, syscall.AF_INET, query); done || !occupied || err != nil {
		t.Fatal("data without NLMSG_DONE was treated as a complete dump")
	}
	done := fakeDiagMessage(syscall.NLMSG_DONE, multi, seq, port, make([]byte, 4))
	valid := append(append([]byte{}, packet...), done...)
	if complete, occupied, err := parseSocketDumpPacket(valid, seq, port, syscall.AF_INET, query); !complete || !occupied || err != nil {
		t.Fatal("successful multipart dump was not accepted")
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"truncated", packet[:len(packet)-1]},
		{"trailing garbage", append(append([]byte{}, valid...), 1)},
		{"unexpected sequence", fakeDiagMessage(sockDiagByFamily, multi, seq+1, port, row)},
		{"wrong port id", fakeDiagMessage(sockDiagByFamily, multi, seq, port+1, row)},
		{"interrupted rows", fakeDiagMessage(sockDiagByFamily, multi|netlinkDumpIntr, seq, port, row)},
		{"interrupted done", fakeDiagMessage(syscall.NLMSG_DONE, multi|netlinkDumpIntr, seq, port, nil)},
		{"nonzero done error", fakeDiagMessage(syscall.NLMSG_DONE, multi, seq, port, []byte{1, 0, 0, 0})},
		{"error message", fakeDiagMessage(syscall.NLMSG_ERROR, multi, seq, port, nil)},
		{"overrun", fakeDiagMessage(syscall.NLMSG_OVERRUN, multi, seq, port, nil)},
		{"not multipart", fakeDiagMessage(sockDiagByFamily, 0, seq, port, row)},
		{"record after done", append(append([]byte{}, done...), packet...)},
		{"wrong family", fakeDiagMessage(sockDiagByFamily, multi, seq, port, fakeSocketRow(syscall.AF_INET6, 7, 8080, "::"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			complete, occupied, err := parseSocketDumpPacket(tc.data, seq, port, syscall.AF_INET, query)
			if complete || occupied || !errors.Is(err, ErrPortCheckUncertain) {
				t.Fatalf("incomplete socket dump accepted: %v", err)
			}
		})
	}
	for _, bad := range [][]byte{
		{4, 0, 11},
		addTestDiagAttr(nil, inetDiagSKV6Only, []byte{2}),
		addTestDiagAttr(addTestDiagAttr(nil, inetDiagSKV6Only, []byte{0}), inetDiagSKV6Only, []byte{1}),
	} {
		ipv6 := fakeSocketRow(syscall.AF_INET6, 7, 8080, "::")
		if conflict, err := socketRowConflicts(append(ipv6, bad...), syscall.AF_INET6, query); conflict || !errors.Is(err, ErrPortCheckUncertain) {
			t.Fatalf("ambiguous IPv6 mode was accepted: %v", err)
		}
	}
}

func TestLocalPortRejectsV6OnlyMappedSocket(t *testing.T) {
	query := portQuery{local: netip.MustParseAddr("192.0.2.10"), first: 8080, last: 8080}
	row := fakeSocketRow(syscall.AF_INET6, 7, 8080, "::ffff:192.0.2.10")
	row = addTestDiagAttr(row, inetDiagSKV6Only, []byte{1})
	if conflict, err := socketRowConflicts(row, syscall.AF_INET6, query); conflict || !errors.Is(err, ErrPortCheckUncertain) {
		t.Fatalf("contradictory mapped socket attributes accepted: %v", err)
	}
}

func TestLocalPortCheckPinsNamespaceBeforeAndAfter(t *testing.T) {
	for _, tc := range []struct {
		name     string
		names    []uint64
		conflict bool
		scanErr  error
		want     error
		scans    int
	}{
		{"wrong namespace before dump", []uint64{8}, false, nil, ErrPortCheckUncertain, 0},
		{"namespace changed after dump", []uint64{7, 8}, false, nil, ErrPortCheckUncertain, 1},
		{"incomplete inventory", []uint64{7, 7}, false, ErrPortCheckUncertain, ErrPortCheckUncertain, 1},
		{"conflict", []uint64{7, 7}, true, nil, ErrPortConflict, 1},
		{"free range", []uint64{7, 7}, false, nil, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks, scans := 0, 0
			err := inspectLocalPorts(t.Context(), 7, func() (uint64, error) {
				if checks >= len(tc.names) {
					t.Fatal("unexpected namespace read")
				}
				namespace := tc.names[checks]
				checks++
				return namespace, nil
			}, func(context.Context) (bool, error) {
				scans++
				return tc.conflict, tc.scanErr
			})
			if !errors.Is(err, tc.want) || scans != tc.scans || checks != len(tc.names) {
				t.Fatalf("unexpected namespace check result: scans=%d checks=%d err=%v", scans, checks, err)
			}
		})
	}
}

func TestTCPBoundInactiveSupportRequiresKernelEnum(t *testing.T) {
	for _, tc := range []struct {
		name string
		btf  []byte
		want bool
	}{
		{"known pseudo-state", testSocketBTF("TCP_BOUND_INACTIVE", tcpBoundInactive), true},
		{"older kernel enum", testSocketBTF("TCP_MAX_STATES", tcpBoundInactive), false},
		{"wrong enum value", testSocketBTF("TCP_BOUND_INACTIVE", tcpBoundInactive+1), false},
		{"truncated metadata", testSocketBTF("TCP_BOUND_INACTIVE", tcpBoundInactive)[:33], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if btfHasBoundInactiveTCP(tc.btf) != tc.want {
				t.Fatal("incorrect bound-inactive feature detection")
			}
		})
	}
	request := socketDumpRequest(syscall.AF_INET6, syscall.IPPROTO_TCP, 1, 2)
	if binary.NativeEndian.Uint32(request[syscall.NLMSG_HDRLEN+4:])&(1<<tcpBoundInactive) == 0 {
		t.Fatal("TCP diagnostic request excluded bound-inactive sockets")
	}
}

func TestLocalPortCheckRejectsInvalidInput(t *testing.T) {
	local := netip.MustParseAddr("192.0.2.10")
	for _, tc := range []struct {
		ns          uint64
		addr        netip.Addr
		protocol    string
		first, last uint16
	}{
		{0, local, "tcp", 8080, 8080},
		{7, netip.MustParseAddr("::ffff:192.0.2.10"), "tcp", 8080, 8080},
		{7, netip.IPv4Unspecified(), "tcp", 8080, 8080},
		{7, local, "TCP", 8080, 8080},
		{7, local, "udp", 0, 8080},
		{7, local, "udp", 8081, 8080},
	} {
		if err := CheckLocalPorts(t.Context(), tc.ns, tc.addr, tc.protocol, tc.first, tc.last); !errors.Is(err, ErrInvalidPortCheck) {
			t.Fatalf("invalid port check was accepted: %v", err)
		}
	}
}

func fakeSocketRow(family, state byte, port uint16, address string) []byte {
	row := make([]byte, inetDiagMsgSize)
	row[0], row[1] = family, state
	binary.BigEndian.PutUint16(row[4:], port)
	copy(row[8:24], netip.MustParseAddr(address).AsSlice())
	return row
}

func fakeDiagMessage(kind, flags uint16, seq, port uint32, data []byte) []byte {
	size := syscall.NLMSG_HDRLEN + len(data)
	row := make([]byte, alignedNetlink(size))
	binary.NativeEndian.PutUint32(row, uint32(size))
	binary.NativeEndian.PutUint16(row[4:], kind)
	binary.NativeEndian.PutUint16(row[6:], flags)
	binary.NativeEndian.PutUint32(row[8:], seq)
	binary.NativeEndian.PutUint32(row[12:], port)
	copy(row[syscall.NLMSG_HDRLEN:], data)
	return row
}

func addTestDiagAttr(row []byte, kind uint16, data []byte) []byte {
	size := 4 + len(data)
	attr := make([]byte, alignedNetlink(size))
	binary.NativeEndian.PutUint16(attr, uint16(size))
	binary.NativeEndian.PutUint16(attr[2:], kind)
	copy(attr[4:], data)
	return append(row, attr...)
}

func testSocketBTF(name string, value uint32) []byte {
	const headerLen, typeLen = 24, 28
	names := "\x00TCP_CLOSE\x00" + name + "\x00"
	buf := make([]byte, headerLen+typeLen)
	order := binary.NativeEndian
	order.PutUint16(buf, 0xeb9f)
	buf[2] = 1
	order.PutUint32(buf[4:], headerLen)
	order.PutUint32(buf[12:], typeLen)
	order.PutUint32(buf[16:], typeLen)
	order.PutUint32(buf[20:], uint32(len(names)))
	t := buf[headerLen:]
	order.PutUint32(t[4:], 6<<24|2)
	order.PutUint32(t[8:], 4)
	order.PutUint32(t[12:], 1)
	order.PutUint32(t[16:], 7)
	order.PutUint32(t[20:], uint32(len("\x00TCP_CLOSE\x00")))
	order.PutUint32(t[24:], value)
	return append(buf, names...)
}
