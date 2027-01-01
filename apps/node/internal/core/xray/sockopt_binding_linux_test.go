//go:build linux

package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

type liveTCPOptions struct {
	protocol  int
	timeout   int
	idle      int
	interval  int
	keepalive int
}

func readLiveTCPOptions(t *testing.T, port, wantPID int, clientAddr net.Addr) liveTCPOptions {
	t.Helper()
	clientTCP, ok := clientAddr.(*net.TCPAddr)
	if !ok || clientTCP.IP.To4() == nil || clientTCP.Port <= 0 {
		t.Fatal("the held stream has no usable TCP client address")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		inodes := socketInodes(port)
		pidfd, _, errno := syscall.Syscall(sysPidfdOpen, uintptr(wantPID), 0, 0)
		if errno != 0 {
			time.Sleep(25 * time.Millisecond)
			continue
		}
		values, found := liveTCPOptionsFromPID(t, pidfd, wantPID, port, clientTCP, inodes)
		_ = syscall.Close(int(pidfd))
		if found {
			return values
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("no accepted TCP socket owned by the Xray process")
	return liveTCPOptions{}
}

func liveTCPOptionsFromPID(t *testing.T, pidfd uintptr, pid, port int, clientAddr *net.TCPAddr, inodes map[string]string) (liveTCPOptions, bool) {
	t.Helper()
	entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		t.Fatal("cannot inspect the Xray file descriptors")
	}
	for _, entry := range entries {
		link, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "fd", entry.Name()))
		if err != nil || !strings.HasPrefix(link, "socket:[") {
			continue
		}
		inode := strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")
		if inodes[inode] != "accepted" {
			continue
		}
		target, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		fd, _, errno := syscall.Syscall(sysPidfdGetfd, pidfd, uintptr(target), 0)
		if errno != 0 {
			t.Fatal("pidfd_getfd could not borrow the accepted Xray socket")
		}
		local, localErr := syscall.Getsockname(int(fd))
		peer, peerErr := syscall.Getpeername(int(fd))
		local4, localOK := local.(*syscall.SockaddrInet4)
		peer4, peerOK := peer.(*syscall.SockaddrInet4)
		clientIP := clientAddr.IP.To4()
		if localErr != nil || peerErr != nil || !localOK || !peerOK || local4.Port != port || peer4.Port != clientAddr.Port || !net.IP(peer4.Addr[:]).Equal(clientIP) {
			_ = syscall.Close(int(fd))
			continue
		}
		protocol, protocolErr := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_PROTOCOL)
		timeout, timeoutErr := syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout)
		idle, idleErr := syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPIDLE)
		interval, intervalErr := syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPINTVL)
		keepalive, keepaliveErr := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_KEEPALIVE)
		_ = syscall.Close(int(fd))
		if errors.Join(protocolErr, timeoutErr, idleErr, intervalErr, keepaliveErr) != nil {
			t.Fatal("getsockopt failed on the accepted Xray socket")
		}
		if protocol != syscall.IPPROTO_TCP {
			t.Fatal("the inspected Xray socket is not TCP")
		}
		return liveTCPOptions{protocol: protocol, timeout: timeout, idle: idle, interval: interval, keepalive: keepalive}, true
	}
	return liveTCPOptions{}, false
}

func readXraySockoptConfig(t *testing.T, path string, port int) ([]byte, map[string]int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("cannot read the Xray config")
	}
	var doc struct {
		Inbounds []struct {
			Port           int `json:"port"`
			StreamSettings struct {
				Sockopt map[string]int `json:"sockopt"`
			} `json:"streamSettings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal("cannot decode the Xray config")
	}
	for _, inbound := range doc.Inbounds {
		if inbound.Port == port {
			return raw, inbound.StreamSettings.Sockopt
		}
	}
	t.Fatal("Xray config lacks the SOCKS inbound")
	return nil, nil
}

func serveSockoptEcho(t *testing.T, listener net.Listener, marker string) {
	t.Helper()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := io.WriteString(conn, marker); err != nil {
					return
				}
				buf := make([]byte, 256)
				for {
					n, err := conn.Read(buf)
					if n > 0 {
						if _, writeErr := conn.Write(buf[:n]); writeErr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
}

func sockoptExchange(t *testing.T, port int, target net.Addr, marker, nonce string) net.Conn {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		stream, err := socksDial(port, "alice", alice.ID, target.String())
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if err := stream.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			_ = stream.Close()
			t.Fatal("set SOCKS-TCP deadline")
		}
		got := make([]byte, len(marker))
		if _, err := io.ReadFull(stream, got); err == nil && string(got) == marker {
			if _, err := io.WriteString(stream, nonce); err == nil {
				echo := make([]byte, len(nonce))
				if _, err := io.ReadFull(stream, echo); err == nil && string(echo) == nonce {
					if err := stream.SetDeadline(time.Time{}); err != nil {
						_ = stream.Close()
						t.Fatal("clear SOCKS-TCP deadline")
					}
					return stream
				}
			}
		}
		_ = stream.Close()
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("bounded SOCKS-TCP marker/echo exchange did not become ready")
	return nil
}

func TestLiveSockoptBinding(t *testing.T) {
	if os.Getenv("ICESLAB_XHTTP_LIVE") != "1" {
		t.Skip("opt-in: requires isolated loopback and pinned Xray 26.3.27")
	}
	verifyXHTTPLiveIsolation(t)
	bin := verifyXHTTPLiveBinary(t)

	target, socksPort, apiPort := sockoptEndpoints(t)
	const marker = "through-live-sockopt"
	serveSockoptEcho(t, target, marker)
	dir := t.TempDir()
	a := New(Config{
		ConfigPath: filepath.Join(dir, "server.json"), BinaryPath: bin,
		Inbound: InboundConfig{ApiPort: apiPort, ListenHost: "127.0.0.1"},
	}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.Stop(ctx); err != nil {
			t.Error("cannot stop Xray adapter")
		}
	})
	if err := a.AddUser(core.User{UserID: "sockopt-fixture", Username: "alice", XrayUUID: alice.ID}); err != nil {
		t.Fatal("cannot register synthetic SOCKS user")
	}
	if err := a.Start(t.Context()); err != nil {
		t.Fatal("cannot start Xray 26.3.27")
	}
	apply := func(extra string) {
		t.Helper()
		if err := a.ApplyInbound(socksPort, sockoptWire(extra)); err != nil {
			t.Fatal("cannot apply synthetic SOCKS inbound")
		}
	}
	apply("")
	initial, initialSockopt := readXraySockoptConfig(t, a.cfg.ConfigPath, socksPort)
	if len(initialSockopt) != 0 {
		t.Fatal("empty sockopt unexpectedly appeared in the initial config")
	}

	stream := sockoptExchange(t, socksPort, target.Addr(), marker, "initial-nonce")
	defer stream.Close()
	a.mu.Lock()
	if a.proc == nil || a.proc.PID() <= 0 {
		a.mu.Unlock()
		t.Fatal("Xray has no running process")
	}
	initialPID := a.proc.PID()
	a.mu.Unlock()

	apply(`,"tcpUserTimeout":null,"tcpKeepAliveIdle":null,"tcpKeepAliveInterval":null`)
	nullConfig, nullSockopt := readXraySockoptConfig(t, a.cfg.ConfigPath, socksPort)
	if !bytes.Equal(initial, nullConfig) || len(nullSockopt) != 0 {
		t.Fatal("null sockopt changed the published config")
	}
	a.mu.Lock()
	nullPID := a.proc != nil && a.proc.PID() == initialPID
	a.mu.Unlock()
	if !nullPID {
		t.Fatal("null sockopt restarted Xray")
	}
	if _, err := io.WriteString(stream, "held-after-null"); err != nil {
		t.Fatal("held SOCKS-TCP exchange was lost after null update")
	}
	echo := make([]byte, len("held-after-null"))
	if _, err := io.ReadFull(stream, echo); err != nil || string(echo) != "held-after-null" {
		t.Fatal("held SOCKS-TCP echo was lost after null update")
	}
	initialLive := readLiveTCPOptions(t, socksPort, initialPID, stream.LocalAddr())

	apply(`,"tcpUserTimeout":3000,"tcpKeepAliveIdle":7,"tcpKeepAliveInterval":2`)
	positiveConfig, positiveSockopt := readXraySockoptConfig(t, a.cfg.ConfigPath, socksPort)
	if positiveSockopt["tcpUserTimeout"] != 3000 || positiveSockopt["tcpKeepAliveIdle"] != 7 || positiveSockopt["tcpKeepAliveInterval"] != 2 {
		t.Fatal("positive sockopt values were not published")
	}
	if bytes.Equal(initial, positiveConfig) {
		t.Fatal("positive sockopt update did not change the config")
	}
	if err := stream.Close(); err != nil {
		t.Fatal("close null-update SOCKS-TCP stream")
	}
	stream = sockoptExchange(t, socksPort, target.Addr(), marker, "positive-nonce")
	a.mu.Lock()
	positivePID := a.proc.PID()
	a.mu.Unlock()
	live := readLiveTCPOptions(t, socksPort, positivePID, stream.LocalAddr())
	if live.protocol != syscall.IPPROTO_TCP || live.timeout != 3000 || live.idle != 7 || live.interval != 2 || live.keepalive != 1 {
		t.Fatal("accepted Xray TCP socket has unexpected live sockopt values")
	}

	apply("")
	restored, restoredSockopt := readXraySockoptConfig(t, a.cfg.ConfigPath, socksPort)
	if !bytes.Equal(initial, restored) || len(restoredSockopt) != 0 {
		t.Fatal("empty sockopt did not restore the initial config")
	}
	if err := stream.Close(); err != nil {
		t.Fatal("close positive-update SOCKS-TCP stream")
	}
	stream = sockoptExchange(t, socksPort, target.Addr(), marker, "restored-nonce")
	a.mu.Lock()
	restoredPID := a.proc.PID()
	a.mu.Unlock()
	restoredLive := readLiveTCPOptions(t, socksPort, restoredPID, stream.LocalAddr())
	if restoredLive != initialLive {
		t.Fatal("restored accepted socket did not return to the initial getsockopt values")
	}
	if err := stream.Close(); err != nil {
		t.Fatal("close restored SOCKS-TCP stream")
	}
}
