//go:build linux

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/hysteria"
)

// TestStatsHysteriaProcess is an opt-in fixture for the complete stats path.
// It intentionally skips unless a caller supplies the private fixture
// directory. The directory contains only local test material:
// server.crt, server.key and ca.crt. REPLAY=1 starts only the HTTP routes over
// the same journal, so a restart can be checked without starting Hysteria.
func TestStatsHysteriaProcess(t *testing.T) {
	dir := os.Getenv("ICESLAB_STATS_FIXTURE_DIR")
	if dir == "" {
		t.Skip("set ICESLAB_STATS_FIXTURE_DIR for the opt-in stats fixture")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("stats fixture directory unavailable: %v", err)
	}
	for _, name := range []string{"server.crt", "server.key", "ca.crt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("stats fixture is missing %s", name)
		}
	}

	nodeID := os.Getenv("ICESLAB_STATS_NODE")
	if nodeID == "" {
		nodeID = "stats-fixture-node"
	}
	userID := os.Getenv("ICESLAB_STATS_USER")
	if userID == "" {
		userID = "00000000-0000-4000-8000-000000000001"
	}

	if os.Getenv("ICESLAB_STATS_REPLAY") == "1" {
		runStatsReplay(t, dir, nodeID)
		return
	}
	if os.Getenv("ICESLAB_STATS_SYNTHETIC") == "1" {
		runSyntheticStats(t, dir, nodeID, userID)
		return
	}
	if os.Getenv("HYSTERIA_BIN") == "" {
		t.Fatal("set HYSTERIA_BIN for the native Hysteria stats fixture")
	}
	runNativeHysteriaStats(t, dir, nodeID, userID)
}

func runSyntheticStats(t *testing.T, dir, nodeID, userID string) {
	t.Helper()
	adapter := statsDeliveryAdapter(core.Stats{
		Users:        []core.UserStats{{UserID: userID, BytesIn: 100, BytesOut: 20}},
		TotalBytesIn: 100, TotalBytesOut: 20,
	})
	s := newServerWith(t, adapter)
	s.cfg.Payload.NodeID = nodeID
	s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")

	httpServer, httpAddr := startStatsHTTPS(t, s, dir)
	defer stopStatsHTTPS(t, httpServer)
	writeStatsReady(t, dir, httpAddr)
	waitStatsStop(t, dir)
}

func runStatsReplay(t *testing.T, dir, nodeID string) {
	t.Helper()
	s := newServerWith(t)
	s.cfg.Payload.NodeID = nodeID
	s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
	httpServer, httpAddr := startStatsHTTPS(t, s, dir)
	defer stopStatsHTTPS(t, httpServer)
	writeStatsReady(t, dir, httpAddr)
	waitStatsStop(t, dir)
}

func runNativeHysteriaStats(t *testing.T, dir, nodeID, userID string) {
	t.Helper()
	serverCert, err := os.ReadFile(filepath.Join(dir, "server.crt"))
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := os.ReadFile(filepath.Join(dir, "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	password := "fixture-hysteria-password"
	statsPort := statsTCPPort(t)
	listenPort := statsUDPPort(t)
	hy := hysteria.New(hysteria.Config{
		BinaryPath:         os.Getenv("HYSTERIA_BIN"),
		ConfigPath:         filepath.Join(dir, "hysteria.yaml"),
		AuthCallbackPort:   statsTCPPort(t),
		TrafficStatsListen: net.JoinHostPort("127.0.0.1", strconv.Itoa(statsPort)),
		TrafficStatsSecret: "fixture-stats-token",
	}, slog.New(slog.DiscardHandler))
	if err := hy.AddUser(core.User{UserID: userID, HysteriaPassword: password}); err != nil {
		t.Fatal(err)
	}
	cfg, err := json.Marshal(map[string]string{"tlsCertPem": string(serverCert), "tlsKeyPem": string(serverKey)})
	if err != nil {
		t.Fatal(err)
	}
	if err := hy.ApplyInbound(listenPort, cfg); err != nil {
		t.Fatalf("apply Hysteria inbound: %v", err)
	}
	// Keep the fixture private even when invoked outside the CI container.
	configPath := filepath.Join(dir, "hysteria.yaml")
	rendered, err := os.ReadFile(configPath)
	prefix := []byte(fmt.Sprintf("listen: :%d\n", listenPort))
	if err != nil || !bytes.Contains(rendered, prefix) {
		t.Fatal("unexpected native listen address")
	}
	local := bytes.Replace(rendered, prefix, []byte(fmt.Sprintf("listen: 127.0.0.1:%d\n", listenPort)), 1)
	if err := os.WriteFile(configPath, local, 0600); err != nil {
		t.Fatal(err)
	}
	if err := hy.Start(t.Context()); err != nil {
		t.Fatalf("start Hysteria: %v", err)
	}
	defer func() { _ = hy.Stop(context.Background()) }()
	waitHysteriaUDP(t, listenPort)

	s := newServerWith(t, hy)
	s.cfg.Payload.NodeID = nodeID
	s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
	httpServer, httpAddr := startStatsHTTPS(t, s, dir)
	defer stopStatsHTTPS(t, httpServer)

	echoAddr, stopEcho := startStatsEcho(t)
	defer stopEcho()
	socksPort := statsTCPPort(t)
	clientPath := filepath.Join(dir, "hysteria-client.yaml")
	clientYAML := fmt.Sprintf("server: 127.0.0.1:%d\nauth: %s\ntls:\n  insecure: true\nsocks5:\n  listen: 127.0.0.1:%d\n", listenPort, password, socksPort)
	if err := os.WriteFile(clientPath, []byte(clientYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	clientCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(clientCtx, os.Getenv("HYSTERIA_BIN"), "client", "-c", clientPath)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Hysteria client: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	if err := statsProxyRoundTrip(t, socksPort, echoAddr); err != nil {
		t.Fatalf("Hysteria loopback traffic: %v", err)
	}
	writeStatsReady(t, dir, httpAddr)
	waitStatsStop(t, dir)
}

func startStatsHTTPS(t *testing.T, s *Server, dir string) (*http.Server, string) {
	t.Helper()
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("invalid fixture CA")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	})
	httpServer := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = httpServer.Serve(tlsLn) }()
	return httpServer, ln.Addr().String()
}

func stopStatsHTTPS(t *testing.T, s *http.Server) {
	t.Helper()
	_ = s.Shutdown(context.Background())
}

func waitHysteriaUDP(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		conn, err := net.ListenPacket("udp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return
		}
		_ = conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("Hysteria UDP listener did not become ready")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func writeStatsReady(t *testing.T, dir, addr string) {
	t.Helper()
	tmp := filepath.Join(dir, "ready.tmp")
	if err := os.WriteFile(tmp, []byte(addr+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "ready")); err != nil {
		t.Fatal(err)
	}
}

func waitStatsStop(t *testing.T, dir string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read stop marker: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("parent did not request node shutdown")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func startStatsEcho(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-stop:
					return
				default:
				}
				continue
			}
			go func(c net.Conn) { defer c.Close(); _, _ = io.Copy(c, c) }(conn)
		}
	}()
	return ln.Addr().String(), func() { close(stop); _ = ln.Close() }
}

func statsProxyRoundTrip(t *testing.T, socksPort int, target string) error {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(socksPort)), 300*time.Millisecond)
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			err = socksConnect(conn, target)
			if err == nil {
				payload := []byte("iceslab-stats-fixture-traffic")
				if _, err = conn.Write(payload); err == nil {
					got := make([]byte, len(payload))
					_, err = io.ReadFull(conn, got)
					if err == nil && string(got) == string(payload) {
						_ = conn.Close()
						return nil
					}
				}
			}
			_ = conn.Close()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("SOCKS5 traffic did not complete: %w", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func socksConnect(conn net.Conn, target string) error {
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		return err
	}
	choice := make([]byte, 2)
	if _, err := io.ReadFull(conn, choice); err != nil {
		return err
	}
	if choice[1] != 0 {
		return fmt.Errorf("SOCKS5 auth method %d", choice[1])
	}
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("bad target port")
	}
	request := []byte{5, 1, 0, 3, byte(len(host))}
	request = append(request, host...)
	var portBytes [2]byte
	binary.BigEndian.PutUint16(portBytes[:], uint16(port))
	request = append(request, portBytes[:]...)
	if _, err := conn.Write(request); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	header := make([]byte, 4)
	if _, err := io.ReadFull(reader, header); err != nil {
		return err
	}
	if header[1] != 0 {
		return fmt.Errorf("SOCKS5 connect reply %d", header[1])
	}
	var n int
	switch header[3] {
	case 1:
		n = 4
	case 3:
		length, err := reader.ReadByte()
		if err != nil {
			return err
		}
		n = int(length)
	case 4:
		n = 16
	default:
		return fmt.Errorf("SOCKS5 address type %d", header[3])
	}
	address := make([]byte, n+2)
	_, err = io.ReadFull(reader, address)
	return err
}

func statsTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func statsUDPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.LocalAddr().(*net.UDPAddr).Port
}
