package addressinventory

import (
	"context"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/google/uuid"
)

func newSystemInventory(node uuid.UUID, observers []reflector) *Inventory {
	return &Inventory{
		node: node, generation: uuid.New(), interval: time.Minute,
		observers: observers, collect: collectLinux, watch: watchLinux,
		observe: func(ctx context.Context, observer reflector, source sourceAddress) (netip.Addr, error) {
			return measure(ctx, observer, source, dialBound, nil)
		},
	}
}

func watchLinux(ctx context.Context, notify func()) {
	for ctx.Err() == nil {
		watchRouteSocket(ctx, notify)
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func watchRouteSocket(ctx context.Context, notify func()) {
	// RTMGRP_LINK, IPV4_IFADDR, IPV4_ROUTE, IPV6_IFADDR, IPV6_ROUTE.
	const groups = 0x1 | 0x10 | 0x40 | 0x100 | 0x400
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return
	}
	defer syscall.Close(fd)
	wait := syscall.NsecToTimeval(time.Second.Nanoseconds())
	if syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &wait) != nil ||
		syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: groups}) != nil {
		return
	}
	// Reconcile after subscribing, including changes while the watcher was down.
	notify()
	defer notify()
	buf := make([]byte, 64*1024)
	for ctx.Err() == nil {
		_, from, err := syscall.Recvfrom(fd, buf, 0)
		if err == syscall.EAGAIN || err == syscall.EINTR {
			continue
		}
		if err != nil {
			return
		}
		if peer, ok := from.(*syscall.SockaddrNetlink); ok && peer.Pid == 0 {
			notify()
		}
	}
}

func dialBound(ctx context.Context, source sourceAddress, target netip.AddrPort) (net.Conn, error) {
	dialer := net.Dialer{
		LocalAddr: &net.TCPAddr{IP: source.prefix.Addr().AsSlice()},
		Control: func(_, _ string, socket syscall.RawConn) error {
			var err error
			if controlErr := socket.Control(func(fd uintptr) {
				err = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, source.interfaceName)
			}); controlErr != nil {
				return controlErr
			}
			return err
		},
	}
	network := "tcp6"
	if target.Addr().Is4() {
		network = "tcp4"
	}
	return dialer.DialContext(ctx, network, target.String())
}
