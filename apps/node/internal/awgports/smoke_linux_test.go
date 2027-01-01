package awgports

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The opt-in caller supplies parent namespace inodes and starts this test
// with unshare -Urn as an ordinary user. This test never sends packets.
func TestAWGPortsIsolatedSmoke(t *testing.T) {
	if os.Getenv("ICESLAB_AWGPORTS_SMOKE") != "1" {
		t.Skip("requires a disposable unprivileged user and network namespace")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	namespace := requireAWGPortSmokeNamespace(t)
	// Freebind allows non-routable synthetic fixtures without adding addresses
	// to lo. The conflict checker never sets it or opens any transport socket.
	local := netip.MustParseAddr("192.0.2.10")
	for _, tc := range []struct {
		name, transport, address string
		v6Only, listen           bool
		want                     error
		needsBoundInactive       bool
	}{
		{name: "UDP matching IPv4", transport: "udp", address: local.String(), want: ErrPortConflict},
		{name: "UDP other IPv4", transport: "udp", address: "192.0.2.11"},
		{name: "UDP IPv4 wildcard", transport: "udp", address: "0.0.0.0", want: ErrPortConflict},
		{name: "UDP dual-stack wildcard", transport: "udp", address: "::", want: ErrPortConflict},
		{name: "UDP IPv6-only wildcard", transport: "udp", address: "::", v6Only: true},
		{name: "TCP bound before listen", transport: "tcp", address: local.String(), needsBoundInactive: true, want: ErrPortConflict},
		{name: "TCP listening", transport: "tcp", address: local.String(), listen: true, want: ErrPortConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Force the subtest itself to stay on the guarded OS namespace.
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			if current := requireAWGPortSmokeNamespace(t); current != namespace {
				t.Fatal("smoke subtest started in another network namespace")
			}
			port := openAWGSmokeSocket(t, tc.transport, netip.MustParseAddr(tc.address), tc.v6Only, tc.listen)
			err := CheckLocalPorts(t.Context(), namespace, local, tc.transport, port, port)
			if tc.needsBoundInactive && errors.Is(err, errTCPBoundInactiveUnavailable) {
				t.Skip("BLOCKED: kernel TCP_BOUND_INACTIVE support is unavailable")
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("port conflict check: got %v, want %v", err, tc.want)
			}
		})
	}
}

func requireAWGPortUserNetwork(t *testing.T) uint64 {
	t.Helper()
	parentNet := smokeParentInode(t, "ICESLAB_AWGPORTS_PARENT_NET")
	parentUser := smokeParentInode(t, "ICESLAB_AWGPORTS_PARENT_USER")
	network, netErr := currentNetworkNamespace()
	userInfo, userErr := os.Stat("/proc/thread-self/ns/user")
	if netErr != nil || userErr != nil || network == parentNet || os.Geteuid() != 0 {
		t.Fatal("smoke requires a distinct non-host network and mapped root")
	}
	user, ok := userInfo.Sys().(*syscall.Stat_t)
	if !ok || user.Ino == parentUser || user.Ino == 0 {
		t.Fatal("smoke requires a distinct user namespace")
	}
	uidMap, err := os.ReadFile("/proc/self/uid_map")
	fields := strings.Fields(string(uidMap))
	if err != nil || len(fields) != 3 || fields[0] != "0" || fields[2] != "1" {
		t.Fatal("smoke requires a single-user root mapping")
	}
	parentUID, err := strconv.ParseUint(fields[1], 10, 32)
	if err != nil || parentUID == 0 {
		t.Fatal("smoke requires an unprivileged host UID")
	}
	return network
}

func requireAWGPortSmokeNamespace(t *testing.T) uint64 {
	t.Helper()
	network := requireAWGPortUserNetwork(t)
	links, err := net.Interfaces()
	if err != nil || len(links) != 1 || links[0].Name != "lo" || links[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("smoke namespace must contain only loopback")
	}
	return network
}

func smokeParentInode(t *testing.T, key string) uint64 {
	t.Helper()
	inode, err := strconv.ParseUint(os.Getenv(key), 10, 64)
	if err != nil || inode == 0 {
		t.Fatalf("missing parent namespace inode in %s", key)
	}
	return inode
}

func openAWGSmokeSocket(t *testing.T, transport string, addr netip.Addr, v6Only, listen bool) uint16 {
	t.Helper()
	family := syscall.AF_INET
	kind, protocol := syscall.SOCK_DGRAM, syscall.IPPROTO_UDP
	if !addr.Is4() {
		family = syscall.AF_INET6
	}
	if transport == "tcp" {
		kind, protocol = syscall.SOCK_STREAM, syscall.IPPROTO_TCP
	}
	fd, err := syscall.Socket(family, kind|syscall.SOCK_CLOEXEC, protocol)
	if err != nil {
		t.Fatal("could not open synthetic transport socket")
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	var bindAddr syscall.Sockaddr
	if addr.Is4() {
		if !addr.IsUnspecified() && syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_FREEBIND, 1) != nil {
			t.Fatal("could not enable freebind on synthetic socket")
		}
		bindAddr = &syscall.SockaddrInet4{Addr: addr.As4()}
	} else {
		only := 0
		if v6Only {
			only = 1
		}
		if syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, only) != nil {
			t.Fatal("could not configure IPv6 mode on synthetic socket")
		}
		bindAddr = &syscall.SockaddrInet6{Addr: addr.As16()}
	}
	if syscall.Bind(fd, bindAddr) != nil {
		t.Fatal("could not bind synthetic transport socket")
	}
	if listen && syscall.Listen(fd, 1) != nil {
		t.Fatal("could not listen on synthetic transport socket")
	}
	bound, err := syscall.Getsockname(fd)
	if err == nil {
		switch address := bound.(type) {
		case *syscall.SockaddrInet4:
			if address.Port > 0 {
				return uint16(address.Port)
			}
		case *syscall.SockaddrInet6:
			if address.Port > 0 {
				return uint16(address.Port)
			}
		}
	}
	t.Fatal("could not identify bound synthetic port")
	return 0
}
