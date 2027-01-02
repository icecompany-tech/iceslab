package awgports

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"syscall"
	"time"
)

const (
	netlinkSockDiag  = 4
	sockDiagByFamily = 20
	inetDiagReqSize  = 56
	inetDiagMsgSize  = 72
	inetDiagSKV6Only = 11
	netlinkDumpIntr  = 0x10
	netlinkTypeMask  = 0x3fff
	tcpBoundInactive = 13 // Linux TCP_BOUND_INACTIVE diagnostic pseudo-state
	maxDiagDumpBytes = 16 << 20
)

func dumpLocalPorts(ctx context.Context, query portQuery) (bool, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, netlinkSockDiag)
	if err != nil {
		return false, ErrPortCheckUncertain
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return false, ErrPortCheckUncertain
	}
	addr, err := syscall.Getsockname(fd)
	if err != nil {
		return false, ErrPortCheckUncertain
	}
	sender, ok := addr.(*syscall.SockaddrNetlink)
	if !ok || sender.Pid == 0 || sender.Groups != 0 {
		return false, ErrPortCheckUncertain
	}
	wait := syscall.NsecToTimeval((100 * time.Millisecond).Nanoseconds())
	if syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &wait) != nil ||
		syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_SNDTIMEO, &wait) != nil {
		return false, ErrPortCheckUncertain
	}

	for i, family := range [...]byte{syscall.AF_INET, syscall.AF_INET6} {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		seq := uint32(i + 1)
		request := socketDumpRequest(family, query.protocol, seq, sender.Pid)
		if err := syscall.Sendto(fd, request, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
			return false, ErrPortCheckUncertain
		}
		familyConflict, err := readSocketDump(ctx, fd, seq, sender.Pid, family, query)
		if err != nil {
			return false, err
		}
		if familyConflict {
			return true, nil
		}
	}
	return false, nil
}

func socketDumpRequest(family, protocol byte, seq, port uint32) []byte {
	request := make([]byte, syscall.NLMSG_HDRLEN+inetDiagReqSize)
	binary.NativeEndian.PutUint32(request, uint32(len(request)))
	binary.NativeEndian.PutUint16(request[4:], sockDiagByFamily)
	binary.NativeEndian.PutUint16(request[6:], syscall.NLM_F_REQUEST|syscall.NLM_F_DUMP)
	binary.NativeEndian.PutUint32(request[8:], seq)
	binary.NativeEndian.PutUint32(request[12:], port)
	body := request[syscall.NLMSG_HDRLEN:]
	body[0], body[1] = family, protocol
	binary.NativeEndian.PutUint32(body[4:], ^uint32(0)) // All states, including TCP_BOUND_INACTIVE.
	binary.NativeEndian.PutUint32(body[48:], ^uint32(0))
	binary.NativeEndian.PutUint32(body[52:], ^uint32(0))
	return request
}

func readSocketDump(ctx context.Context, fd int, seq, port uint32, family byte, query portQuery) (bool, error) {
	buffer := make([]byte, 64<<10)
	total := 0
	var conflict bool
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, _, flags, addr, err := syscall.Recvmsg(fd, buffer, nil, 0)
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
			continue
		}
		peer, ok := addr.(*syscall.SockaddrNetlink)
		total += n
		if err != nil || !ok || peer.Pid != 0 || peer.Groups != 0 ||
			flags&(syscall.MSG_TRUNC|syscall.MSG_CTRUNC) != 0 || n < syscall.NLMSG_HDRLEN || n > len(buffer) ||
			total > maxDiagDumpBytes {
			return false, ErrPortCheckUncertain
		}
		done, occupied, err := parseSocketDumpPacket(buffer[:n], seq, port, family, query)
		if err != nil {
			return false, err
		}
		conflict = conflict || occupied
		if done {
			return conflict, nil
		}
	}
}

func alignedNetlink(size int) int { return (size + 3) &^ 3 }

func parseSocketDumpPacket(packet []byte, seq, port uint32, family byte, query portQuery) (done, conflict bool, err error) {
	messages, parseErr := syscall.ParseNetlinkMessage(packet)
	if parseErr != nil || len(messages) == 0 {
		return false, false, ErrPortCheckUncertain
	}
	consumed := 0
	for _, msg := range messages {
		header := msg.Header
		consumed += alignedNetlink(int(header.Len))
		if done || header.Seq != seq || header.Pid != port || header.Flags&netlinkDumpIntr != 0 ||
			header.Flags&syscall.NLM_F_MULTI == 0 {
			return false, false, ErrPortCheckUncertain
		}
		switch header.Type {
		case syscall.NLMSG_DONE:
			if len(msg.Data) != 0 && (len(msg.Data) != 4 || binary.NativeEndian.Uint32(msg.Data) != 0) {
				return false, false, ErrPortCheckUncertain
			}
			done = true
		case sockDiagByFamily:
			occupied, err := socketRowConflicts(msg.Data, family, query)
			if err != nil {
				return false, false, err
			}
			conflict = conflict || occupied
		default:
			return false, false, ErrPortCheckUncertain
		}
	}
	if consumed != len(packet) {
		return false, false, ErrPortCheckUncertain
	}
	return done, conflict, nil
}

func socketRowConflicts(row []byte, family byte, query portQuery) (bool, error) {
	if len(row) < inetDiagMsgSize || row[0] != family || row[1] == 0 || row[1] > tcpBoundInactive {
		return false, ErrPortCheckUncertain
	}
	var addr netip.Addr
	switch family {
	case syscall.AF_INET:
		if !bytes.Equal(row[12:24], make([]byte, 12)) {
			return false, ErrPortCheckUncertain
		}
		addr = netip.AddrFrom4([4]byte(row[8:12]))
	case syscall.AF_INET6:
		addr = netip.AddrFrom16([16]byte(row[8:24]))
	default:
		return false, ErrPortCheckUncertain
	}
	v6Only, err := diagV6Only(row[inetDiagMsgSize:], family)
	if err != nil {
		return false, err
	}
	port := binary.BigEndian.Uint16(row[4:])
	if port < query.first || port > query.last {
		return false, nil
	}
	if family == syscall.AF_INET6 && v6Only {
		if addr.Is4In6() {
			return false, ErrPortCheckUncertain
		}
		return false, nil
	}
	// The kernel does not necessarily report SKV6ONLY for every state.
	// Treat a wildcard with unknown IPv6-only status as dual stack.
	addr = addr.Unmap()
	return addr.IsUnspecified() || addr == query.local, nil
}

func diagV6Only(raw []byte, family byte) (bool, error) {
	var found, only bool
	for len(raw) > 0 {
		if len(raw) < 4 {
			return false, ErrPortCheckUncertain
		}
		size := int(binary.NativeEndian.Uint16(raw))
		kind := binary.NativeEndian.Uint16(raw[2:]) & netlinkTypeMask
		step := alignedNetlink(size)
		if size < 4 || step > len(raw) {
			return false, ErrPortCheckUncertain
		}
		if kind == inetDiagSKV6Only {
			if found || family != syscall.AF_INET6 || size != 5 || raw[4] > 1 {
				return false, ErrPortCheckUncertain
			}
			found, only = true, raw[4] == 1
		}
		raw = raw[step:]
	}
	return only, nil
}
