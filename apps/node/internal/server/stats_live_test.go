//go:build linux

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/hysteria"
)

// TestStatsDeliveryProcess is an opt-in fixture for the complete stats path.
// It intentionally skips unless a caller supplies the private fixture
// directory. The directory contains only local test material:
// server.crt, server.key and ca.crt. REPLAY=1 starts only the HTTP routes over
// the same journal, so a restart can be checked without starting a core.
func TestStatsDeliveryProcess(t *testing.T) {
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
	if os.Getenv("SINGBOX_BIN") != "" {
		serveStatsSingbox(t, dir, nodeID, userID)
		return
	}
	if os.Getenv("XRAY_BIN") != "" {
		serveStatsAdapter(t, dir, nodeID, startStatsShadowsocks(t, dir, userID))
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
	serveStatsAdapter(t, dir, nodeID, adapter)
}

func serveStatsAdapter(t *testing.T, dir, nodeID string, adapter core.CoreAdapter) {
	t.Helper()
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

// Keep only fixed labels. Neither core logs nor rendered configuration can
// cross the fixture boundary, even if a subprocess prints its arguments.
type statsDiagnostics struct {
	mu     sync.Mutex
	labels map[string]bool
}

func (d *statsDiagnostics) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	line := strings.ToLower(string(p))
	for _, label := range []string{"subprocess exited", "connected to server", "authentication failed", "auth rejected", "connection refused", "timeout", "invalid config", "permission denied", "tls", "certificate", "handshake", "crypto_error", "internal error", "alert", "bad certificate", "x509", "no application protocol", "unrecognized name", "unsupported", "no supported versions", "invalid port", "address already in use", "socks5", "no such file", "home directory", "missing port", "failed to load", "failed to start", "invalid address", "panic", "udp", "quic", "resolver", "no such host", "network is unreachable", "failed to connect", "auth error", "sni"} {
		if strings.Contains(line, label) {
			d.labels[label] = true
		}
	}
	return len(p), nil
}

func statsLog(t *testing.T, role string) *statsDiagnostics {
	d := &statsDiagnostics{labels: map[string]bool{}}
	t.Cleanup(func() {
		if t.Failed() {
			d.mu.Lock()
			defer d.mu.Unlock()
			t.Logf("stats fixture %s diagnostics: %v", role, d.labels)
		}
	})
	return d
}

// Keep the node management key separate from the QUIC server identity.
func statsCoreIdentity(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"stats.test"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})
}

func TestStatsCoreIdentity(t *testing.T) {
	cert, key := statsCoreIdentity(t)
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(cert)
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "stats.test", Roots: roots}); err != nil {
		t.Fatal(err)
	}
}

func runNativeHysteriaStats(t *testing.T, dir, nodeID, userID string) {
	t.Helper()
	serverCert, serverKey := statsCoreIdentity(t)
	trustPath := filepath.Join(dir, "core-trust.crt")
	if err := os.WriteFile(trustPath, serverCert, 0600); err != nil {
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
	}, slog.New(slog.NewTextHandler(statsLog(t, "server"), nil)))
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
	// Wait for the actual service instead of briefly binding its UDP port.
	// A probe that races the server bind can force the subprocess to exit.
	waitStatsListener(t, statsPort)

	s := newServerWith(t, hy)
	s.cfg.Payload.NodeID = nodeID
	s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
	httpServer, httpAddr := startStatsHTTPS(t, s, dir)
	defer stopStatsHTTPS(t, httpServer)

	echoAddr, stopEcho := startStatsEcho(t)
	defer stopEcho()
	socksPort := statsTCPPort(t)
	clientPath := filepath.Join(dir, "hysteria-client.yaml")
	clientYAML := fmt.Sprintf("server: 127.0.0.1:%d\nauth: %s\ntls:\n  sni: stats.test\n  ca: %s\nsocks5:\n  listen: 127.0.0.1:%d\n", listenPort, password, trustPath, socksPort)
	if err := os.WriteFile(clientPath, []byte(clientYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	clientCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(clientCtx, os.Getenv("HYSTERIA_BIN"), "client", "-c", clientPath)
	log := statsLog(t, "client")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Hysteria client: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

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

func waitStatsListener(t *testing.T, port int) {
	t.Helper()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		conn, err := net.DialTimeout("tcp4", addr, 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
	}
	t.Fatal("stats fixture listener did not open on loopback")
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
				if os.Getenv("ICESLAB_STATS_SECOND_ECHO") == "1" {
					payload = []byte("second-echo-after-commit")
				}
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
	ip := net.ParseIP(host).To4()
	if ip == nil || !ip.IsLoopback() {
		return errors.New("expected a loopback echo target")
	}
	request := append([]byte{5, 1, 0, 1}, ip...)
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
