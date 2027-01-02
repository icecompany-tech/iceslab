package nativegre

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"runtime"
	"syscall"
	"time"
)

const (
	netlinkTypeMask      = 0x3fff
	netlinkDumpIntr      = 0x10
	netlinkLevel         = 270 // SOL_NETLINK
	netlinkStrictCheck   = 12  // NETLINK_GET_STRICT_CHK
	maxGRENetlinkDump    = 1 << 20
	maxGRENetlinkMessage = 64 << 10
)

func lockLinuxNetworkNamespace(namespace uint64) (func(), error) {
	runtime.LockOSThread()
	info, err := os.Stat("/proc/thread-self/ns/net")
	if err == nil {
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && namespace != 0 && stat.Ino == namespace {
			return runtime.UnlockOSThread, nil
		}
	}
	runtime.UnlockOSThread()
	return nil, greConflict("network namespace mismatch")
}

type greNetlink struct {
	fd       int
	port     uint32
	sequence uint32
}

func openGRENetlink(ctx context.Context, namespace uint64) (*greNetlink, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	unlock, err := lockLinuxNetworkNamespace(namespace)
	if err != nil {
		return nil, err
	}
	// The route socket is bound to the namespace of the creating thread.
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	unlock()
	if err != nil {
		return nil, greReadError(err)
	}
	r := &greNetlink{fd: fd}
	if err := r.bind(); err != nil {
		r.close()
		return nil, greReadError(err)
	}
	return r, nil
}

func (r *greNetlink) bind() error {
	if err := syscall.Bind(r.fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	raw, err := syscall.Getsockname(r.fd)
	if err != nil {
		return err
	}
	local, ok := raw.(*syscall.SockaddrNetlink)
	if !ok || local.Pid == 0 || local.Groups != 0 {
		return syscall.EINVAL
	}
	r.port = local.Pid
	if err := syscall.SetsockoptInt(r.fd, netlinkLevel, netlinkStrictCheck, 1); err != nil {
		return err
	}
	wait := syscall.NsecToTimeval((100 * time.Millisecond).Nanoseconds())
	if err := syscall.SetsockoptTimeval(r.fd, syscall.SOL_SOCKET, syscall.SO_SNDTIMEO, &wait); err != nil {
		return err
	}
	return syscall.SetsockoptTimeval(r.fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &wait)
}

func (r *greNetlink) close() { _ = syscall.Close(r.fd) }

func greReadError(err error) error {
	return fmt.Errorf("%w: rtnetlink read: %w", ErrNativeGREUnready, err)
}

func (r *greNetlink) query(ctx context.Context, kind uint16, data []byte) ([][]byte, error) {
	var response, flags uint16
	switch kind {
	case syscall.RTM_GETLINK:
		response = syscall.RTM_NEWLINK
	case syscall.RTM_GETADDR:
		response, flags = syscall.RTM_NEWADDR, syscall.NLM_F_DUMP
	default:
		return nil, ErrNativeGREInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.sequence++
	header := make([]byte, syscall.NLMSG_HDRLEN)
	binary.NativeEndian.PutUint32(header, uint32(len(header)+len(data)))
	binary.NativeEndian.PutUint16(header[4:], kind)
	binary.NativeEndian.PutUint16(header[6:], syscall.NLM_F_REQUEST|flags)
	binary.NativeEndian.PutUint32(header[8:], r.sequence)
	binary.NativeEndian.PutUint32(header[12:], r.port)
	if err := syscall.Sendto(r.fd, append(header, data...), 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return nil, greReadError(err)
	}
	return r.receive(ctx, response, flags != 0)
}

func (r *greNetlink) receive(ctx context.Context, kind uint16, dump bool) ([][]byte, error) {
	buffer := make([]byte, maxGRENetlinkMessage)
	var result [][]byte
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, _, flags, rawPeer, err := syscall.Recvmsg(r.fd, buffer, nil, 0)
		switch {
		case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EINTR):
			continue
		case err != nil:
			return nil, greReadError(err)
		}
		peer, ok := rawPeer.(*syscall.SockaddrNetlink)
		total += n
		if !ok || peer.Pid != 0 || peer.Groups != 0 || flags&(syscall.MSG_TRUNC|syscall.MSG_CTRUNC) != 0 || n > len(buffer) ||
			n < syscall.NLMSG_HDRLEN || total > maxGRENetlinkDump {
			return nil, greConflict("invalid rtnetlink reply source or size")
		}
		responses, done, err := parseGREReplies(buffer[:n], kind, dump, r.sequence, r.port)
		if err != nil {
			return nil, err
		}
		result = append(result, responses...)
		if done {
			return result, nil
		}
	}
}

func parseGREReplies(packet []byte, kind uint16, dump bool, sequence, port uint32) ([][]byte, bool, error) {
	parsed, err := syscall.ParseNetlinkMessage(packet)
	if err != nil || len(parsed) == 0 {
		return nil, false, greConflict("malformed rtnetlink reply")
	}
	var responses [][]byte
	var bytesRead int
	done := false
	for _, message := range parsed {
		h := message.Header
		bytesRead += alignedNetlink(int(h.Len))
		if h.Seq != sequence || h.Pid != port || h.Flags&netlinkDumpIntr != 0 || done {
			return nil, false, greConflict("unexpected or interrupted rtnetlink reply")
		}
		switch h.Type {
		case syscall.NLMSG_ERROR:
			if len(message.Data) < 4 {
				return nil, false, greConflict("malformed rtnetlink error")
			}
			code := int32(binary.NativeEndian.Uint32(message.Data))
			if code >= 0 {
				return nil, false, greConflict("unexpected rtnetlink acknowledgement")
			}
			return nil, false, greReadError(syscall.Errno(-int64(code)))
		case syscall.NLMSG_DONE:
			if !dump || len(message.Data) != 0 &&
				(len(message.Data) < 4 || binary.NativeEndian.Uint32(message.Data) != 0) {
				return nil, false, greConflict("incomplete rtnetlink address dump")
			}
			done = true
		default:
			if h.Type != kind || (h.Flags&syscall.NLM_F_MULTI != 0) != dump {
				return nil, false, greConflict("unexpected rtnetlink message")
			}
			responses = append(responses, append([]byte(nil), message.Data...))
			done = !dump
		}
	}
	if bytesRead != len(packet) {
		return nil, false, greConflict("trailing rtnetlink data")
	}
	return responses, done, nil
}

func alignedNetlink(size int) int { return (size + 3) &^ 3 }

func parseGREAttrs(raw []byte, link bool) (map[uint16][]byte, error) {
	attrs := make(map[uint16][]byte)
	for len(raw) != 0 {
		if len(raw) < 4 {
			return nil, greConflict("short rtnetlink attribute")
		}
		size := int(binary.NativeEndian.Uint16(raw))
		kind := binary.NativeEndian.Uint16(raw[2:]) & netlinkTypeMask
		next := alignedNetlink(size)
		if size < 4 || next > len(raw) {
			return nil, greConflict("malformed rtnetlink attribute")
		}
		// Link dumps can contain more than one alignment attribute.
		if !link || kind != iflaPad || size != 4 {
			if _, duplicate := attrs[kind]; duplicate {
				return nil, greConflict("duplicate rtnetlink attribute")
			}
			attrs[kind] = raw[4:size]
		}
		raw = raw[next:]
	}
	return attrs, nil
}

func (r *greNetlink) link(ctx context.Context, name string, index int) (greLinkSnapshot, error) {
	data := make([]byte, syscall.SizeofIfInfomsg)
	if name != "" {
		size := 4 + len(name) + 1
		attr := make([]byte, alignedNetlink(size))
		binary.NativeEndian.PutUint16(attr, uint16(size))
		binary.NativeEndian.PutUint16(attr[2:], syscall.IFLA_IFNAME)
		copy(attr[4:], name)
		data = append(data, attr...)
	} else {
		binary.NativeEndian.PutUint32(data[4:], uint32(index))
	}
	replies, err := r.query(ctx, syscall.RTM_GETLINK, data)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	if len(replies) != 1 {
		return greLinkSnapshot{}, greConflict("ambiguous rtnetlink link reply")
	}
	return parseGRELink(replies[0])
}

func parseGRELink(raw []byte) (greLinkSnapshot, error) {
	if len(raw) < syscall.SizeofIfInfomsg {
		return greLinkSnapshot{}, greConflict("short rtnetlink link reply")
	}
	index := int32(binary.NativeEndian.Uint32(raw[4:]))
	if index <= 0 {
		return greLinkSnapshot{}, greConflict("invalid rtnetlink ifindex")
	}
	attrs, err := parseGREAttrs(raw[syscall.SizeofIfInfomsg:], true)
	if err != nil {
		return greLinkSnapshot{}, err
	}
	return greLinkSnapshot{hardware: binary.NativeEndian.Uint16(raw[2:]), index: int(index),
		flags: binary.NativeEndian.Uint32(raw[8:]), attrs: attrs}, nil
}

func (r *greNetlink) addresses(ctx context.Context, index int) ([]greAddress, error) {
	data := make([]byte, syscall.SizeofIfAddrmsg)
	data[0] = syscall.AF_INET
	binary.NativeEndian.PutUint32(data[4:], uint32(index))
	replies, err := r.query(ctx, syscall.RTM_GETADDR, data)
	if err != nil {
		return nil, err
	}
	var result []greAddress
	for _, raw := range replies {
		if len(raw) < syscall.SizeofIfAddrmsg || binary.NativeEndian.Uint32(raw[4:]) != uint32(index) {
			return nil, greConflict("rtnetlink address response outside requested link")
		}
		addr, err := parseGREAddress(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, addr)
	}
	return result, nil
}

func parseGREAddress(raw []byte) (greAddress, error) {
	if len(raw) < syscall.SizeofIfAddrmsg || raw[0] != syscall.AF_INET || raw[1] > 32 {
		return greAddress{}, greConflict("invalid rtnetlink IPv4 address reply")
	}
	attrs, err := parseGREAttrs(raw[syscall.SizeofIfAddrmsg:], false)
	if err != nil {
		return greAddress{}, err
	}
	peer := attrs[syscall.IFA_ADDRESS]
	local := attrs[syscall.IFA_LOCAL]
	if len(peer) != 4 || len(local) != 4 {
		return greAddress{}, greConflict("incomplete rtnetlink IPv4 addresses")
	}
	flags := uint32(raw[2])
	if extended, present := attrs[ifaFlags]; present {
		if len(extended) != 4 || uint8(binary.NativeEndian.Uint32(extended)) != raw[2] {
			return greAddress{}, greConflict("inconsistent rtnetlink address flags")
		}
		flags = binary.NativeEndian.Uint32(extended)
	}
	return greAddress{local: netip.AddrFrom4([4]byte(local)), peer: netip.AddrFrom4([4]byte(peer)),
		prefix: int(raw[1]), scope: raw[3], flags: flags}, nil
}
