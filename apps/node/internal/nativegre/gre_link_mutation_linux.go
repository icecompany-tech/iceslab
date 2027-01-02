package nativegre

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
)

const (
	iflaAFSpec           = 26 // IFLA_AF_SPEC, linux/if_link.h
	iflaInet6AddrGenMode = 8  // IFLA_INET6_ADDR_GEN_MODE, linux/if_link.h
	inet6AddrGenNone     = 1
	nestedNetlinkAttr    = 1 << 15
)

func (r *greNetlink) ipv6Present(ctx context.Context, index int) (bool, error) {
	data := make([]byte, syscall.SizeofIfAddrmsg)
	data[0] = syscall.AF_INET6
	binary.NativeEndian.PutUint32(data[4:], uint32(index))
	replies, err := r.query(ctx, syscall.RTM_GETADDR, data)
	if err != nil {
		return false, err
	}
	for _, reply := range replies {
		if len(reply) < syscall.SizeofIfAddrmsg || reply[0] != syscall.AF_INET6 ||
			binary.NativeEndian.Uint32(reply[4:]) != uint32(index) {
			return false, greConflict("unexpected rtnetlink IPv6 address reply")
		}
	}
	return len(replies) != 0, nil
}

func (r *greNetlink) create(ctx context.Context, tunnel Tunnel, alias string) error {
	return r.writeGRELink(ctx, syscall.RTM_NEWLINK, syscall.NLM_F_CREATE|syscall.NLM_F_EXCL, greCreateData(tunnel, alias))
}

func (r *greNetlink) setOwnerAlias(ctx context.Context, index int, alias string) error {
	return r.writeGRELink(ctx, syscall.RTM_SETLINK, 0, greOwnerAliasData(index, alias))
}

func greOwnerAliasData(index int, alias string) []byte {
	return putGREAttr(greLinkData(index), syscall.IFLA_IFALIAS, append([]byte(alias), 0))
}

func (r *greNetlink) addInner(ctx context.Context, index int, tunnel Tunnel) error {
	return r.writeGRELink(ctx, syscall.RTM_NEWADDR, syscall.NLM_F_CREATE|syscall.NLM_F_EXCL, greInnerData(index, tunnel))
}

func (r *greNetlink) disableIPv6Autogen(ctx context.Context, index int) error {
	ipv6 := putGREAttr(nil, iflaInet6AddrGenMode, []byte{inet6AddrGenNone})
	families := putGREAttr(nil, syscall.AF_INET6|nestedNetlinkAttr, ipv6)
	data := putGREAttr(greLinkData(index), iflaAFSpec|nestedNetlinkAttr, families)
	return r.writeGRELink(ctx, syscall.RTM_SETLINK, 0, data)
}

func greIPv6AutogenOff(link greLinkSnapshot) bool {
	families, err := parseGREAttrs(link.attrs[iflaAFSpec], false)
	if err != nil {
		return false
	}
	ipv6, err := parseGREAttrs(families[syscall.AF_INET6], false)
	return err == nil && bytes.Equal(ipv6[iflaInet6AddrGenMode], []byte{inet6AddrGenNone})
}

func (r *greNetlink) setUp(ctx context.Context, index int) error {
	data := greLinkData(index)
	binary.NativeEndian.PutUint32(data[8:], syscall.IFF_UP)
	binary.NativeEndian.PutUint32(data[12:], syscall.IFF_UP)
	return r.writeGRELink(ctx, syscall.RTM_SETLINK, 0, data)
}

func (r *greNetlink) remove(ctx context.Context, index int) error {
	return r.writeGRELink(ctx, syscall.RTM_DELLINK, 0, greLinkData(index))
}

func greLinkData(index int) []byte {
	body := make([]byte, syscall.SizeofIfInfomsg)
	binary.NativeEndian.PutUint32(body[4:], uint32(index))
	return body
}

func greCreateData(tunnel Tunnel, alias string) []byte {
	// Request the owner marker at creation when supported. Prepare verifies
	// what the kernel actually retained before it changes the down device.
	var params []byte
	params = putGREAttr(params, greLink, binary.NativeEndian.AppendUint32(nil, uint32(tunnel.UnderlayIndex)))
	params = putGREAttr(params, greIFlags, binary.BigEndian.AppendUint16(nil, greWireKey))
	params = putGREAttr(params, greOFlags, binary.BigEndian.AppendUint16(nil, greWireKey))
	params = putGREAttr(params, greIKey, binary.BigEndian.AppendUint32(nil, tunnel.Key))
	params = putGREAttr(params, greOKey, binary.BigEndian.AppendUint32(nil, tunnel.Key))
	params = putGREAttr(params, greLocal, tunnel.LocalOuter.AsSlice())
	params = putGREAttr(params, greRemote, tunnel.RemoteOuter.AsSlice())
	params = putGREAttr(params, grePMTUDisc, []byte{1})
	info := putGREAttr(nil, iflaInfoKind, append([]byte("gre"), 0))
	info = putGREAttr(info, iflaInfoData|nestedNetlinkAttr, params)
	data := greLinkData(0)
	data = putGREAttr(data, syscall.IFLA_IFNAME, append([]byte(tunnel.Name), 0))
	data = putGREAttr(data, syscall.IFLA_IFALIAS, append([]byte(alias), 0))
	data = putGREAttr(data, syscall.IFLA_MTU, binary.NativeEndian.AppendUint32(nil, uint32(tunnel.MTU)))
	return putGREAttr(data, syscall.IFLA_LINKINFO|nestedNetlinkAttr, info)
}

func greInnerData(index int, tunnel Tunnel) []byte {
	data := make([]byte, syscall.SizeofIfAddrmsg)
	data[0], data[1], data[2] = syscall.AF_INET, 31, ifaPermanent
	binary.NativeEndian.PutUint32(data[4:], uint32(index))
	addr := tunnel.LocalInner.Addr().AsSlice()
	data = putGREAttr(data, syscall.IFA_LOCAL, addr)
	data = putGREAttr(data, syscall.IFA_ADDRESS, addr)
	return putGREAttr(data, ifaFlags, binary.NativeEndian.AppendUint32(nil, ifaPermanent|ifaNoPrefixRoute))
}

func putGREAttr(data []byte, kind uint16, value []byte) []byte {
	size := 4 + len(value)
	attr := make([]byte, alignedNetlink(size))
	binary.NativeEndian.PutUint16(attr, uint16(size))
	binary.NativeEndian.PutUint16(attr[2:], kind)
	copy(attr[4:], value)
	return append(data, attr...)
}

func (r *greNetlink) writeGRELink(ctx context.Context, kind, flags uint16, body []byte) error {
	switch kind {
	case syscall.RTM_NEWLINK, syscall.RTM_NEWADDR:
		if flags != syscall.NLM_F_CREATE|syscall.NLM_F_EXCL {
			return ErrNativeGREInvalid
		}
	case syscall.RTM_SETLINK, syscall.RTM_DELLINK:
		if flags != 0 {
			return ErrNativeGREInvalid
		}
	default:
		return ErrNativeGREInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.sequence++
	header := make([]byte, syscall.NLMSG_HDRLEN)
	binary.NativeEndian.PutUint32(header, uint32(len(header)+len(body)))
	binary.NativeEndian.PutUint16(header[4:], kind)
	binary.NativeEndian.PutUint16(header[6:], syscall.NLM_F_REQUEST|syscall.NLM_F_ACK|flags)
	binary.NativeEndian.PutUint32(header[8:], r.sequence)
	binary.NativeEndian.PutUint32(header[12:], r.port)
	err := syscall.Sendto(r.fd, append(bytes.Clone(header), body...), 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK})
	if err != nil {
		return greMutationError(err)
	}
	return r.readGREWriteACK(ctx, header)
}

func (r *greNetlink) readGREWriteACK(ctx context.Context, header []byte) error {
	buffer := make([]byte, maxGRENetlinkMessage)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, _, flags, rawPeer, err := syscall.Recvmsg(r.fd, buffer, nil, 0)
		switch {
		case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EINTR):
			continue
		case err != nil:
			return greMutationError(err)
		}
		peer, ok := rawPeer.(*syscall.SockaddrNetlink)
		if !ok || peer.Pid != 0 || peer.Groups != 0 || flags&(syscall.MSG_TRUNC|syscall.MSG_CTRUNC) != 0 ||
			n < syscall.NLMSG_HDRLEN || n > len(buffer) {
			return greConflict("invalid rtnetlink mutation acknowledgement source")
		}
		return parseGREWriteACK(buffer[:n], header)
	}
}

func parseGREWriteACK(packet, header []byte) error {
	reply, err := syscall.ParseNetlinkMessage(packet)
	if len(header) != syscall.NLMSG_HDRLEN || err != nil || len(reply) != 1 {
		return greConflict("malformed rtnetlink mutation acknowledgement")
	}
	message := reply[0]
	h, body := message.Header, message.Data
	if h.Type != syscall.NLMSG_ERROR || alignedNetlink(int(h.Len)) != len(packet) ||
		h.Seq != binary.NativeEndian.Uint32(header[8:]) || h.Pid != binary.NativeEndian.Uint32(header[12:]) ||
		h.Flags&(syscall.NLM_F_MULTI|netlinkDumpIntr) != 0 || len(body) < 4+syscall.NLMSG_HDRLEN ||
		!bytes.Equal(body[4:4+syscall.NLMSG_HDRLEN], header) {
		return greConflict("unexpected rtnetlink mutation acknowledgement")
	}
	code := int32(binary.NativeEndian.Uint32(body))
	if code == 0 {
		return nil
	}
	if code < -4095 || code > 0 {
		return greConflict("invalid rtnetlink mutation errno")
	}
	return greMutationError(syscall.Errno(-int64(code)))
}

func greMutationError(err error) error {
	if errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("%w: rtnetlink exclusive creation: %w", ErrNativeGREConflict, err)
	}
	return fmt.Errorf("%w: rtnetlink mutation: %w", ErrNativeGREUnready, err)
}
