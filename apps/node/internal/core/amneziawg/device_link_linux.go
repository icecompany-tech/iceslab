//go:build linux

package amneziawg

import (
	"context"
	"encoding/binary"
	"syscall"
)

// Do not resolve the name again during deletion. Keep observing link
// changes across the default PostDown hooks, then address the original
// kernel index. Never retry a lost acknowledgement against a fresh link.
func (d *NFTDeviceFence) removeLink(ctx context.Context, cleanup func() error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.beforeLink || d.index <= 0 || len(d.peers) != 0 || d.readBack(ctx, []DeviceFenceLease{}) != nil || cleanup() != nil || d.readBack(ctx, []DeviceFenceLease{}) != nil {
		return errDeviceFence
	}
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return errDeviceFence
	}
	defer func() { _ = syscall.Close(fd) }()
	if syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &syscall.Timeval{Sec: 2}) != nil {
		return errDeviceFence
	}
	var req [syscall.NLMSG_HDRLEN + syscall.SizeofIfInfomsg]byte
	order := binary.NativeEndian
	order.PutUint32(req[:4], uint32(len(req)))
	order.PutUint16(req[4:6], syscall.RTM_DELLINK)
	order.PutUint16(req[6:8], syscall.NLM_F_REQUEST|syscall.NLM_F_ACK)
	order.PutUint32(req[8:12], 1)
	order.PutUint32(req[syscall.NLMSG_HDRLEN+4:], uint32(d.index))
	if !d.valid(ctx, d.name) || syscall.Sendto(fd, req[:], 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}) != nil {
		return errDeviceFence
	}
	var data [4096]byte
	n, _, flags, from, err := syscall.Recvmsg(fd, data[:], nil, 0)
	src, ok := from.(*syscall.SockaddrNetlink)
	if err != nil || !ok || src.Pid != 0 || flags&syscall.MSG_TRUNC != 0 {
		return errDeviceFence
	}
	messages, err := syscall.ParseNetlinkMessage(data[:n])
	if err != nil || len(messages) != 1 {
		return errDeviceFence
	}
	ack := messages[0]
	if ack.Header.Seq != 1 || ack.Header.Type != syscall.NLMSG_ERROR || len(ack.Data) < 4 || order.Uint32(ack.Data[:4]) != 0 {
		return errDeviceFence
	}
	// The link is gone. Its name-only default deny remains. Close must
	// not mistake the expected deletion for an uncontrolled ownership loss.
	d.lost = true
	_ = syscall.Close(d.watcher)
	d.watcher = -1
	d.closeErr = d.binary.Close()
	return d.closeErr
}
