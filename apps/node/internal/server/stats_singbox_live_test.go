//go:build linux

package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/singbox"
)

const statsSingboxMethod = "2022-blake3-aes-128-gcm"

// startStatsSingbox starts a managed Shadowsocks inbound in sing-box and an
// authenticated sing-box SOCKS client. No traffic or stats read is performed
// here: each invocation of the returned function performs exactly one
// loopback round trip through the client.
func startStatsSingbox(t *testing.T, dir, userID string) (core.CoreAdapter, func()) {
	t.Helper()
	bin := os.Getenv("SINGBOX_BIN")
	if bin == "" {
		t.Skip("set SINGBOX_BIN for the native sing-box stats fixture")
	}

	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	serverPSK := base64.StdEncoding.EncodeToString(key[:])
	serverPort := statsTCPPort(t)
	ssmPort := statsTCPPort(t)
	a := singbox.New(singbox.Config{
		Protocol:    "shadowsocks",
		BinaryPath:  bin,
		ConfigPath:  filepath.Join(dir, "singbox-server.json"),
		SSMListen:   fmt.Sprintf("127.0.0.1:%d", ssmPort),
		StatsListen: "",
	}, slog.New(slog.NewTextHandler(statsLog(t, "singbox-server"), nil)))
	if err := a.Start(t.Context()); err != nil {
		t.Fatalf("start sing-box adapter: %v", err)
	}
	t.Cleanup(func() { _ = a.Stop(context.Background()) })
	if err := a.AddUser(core.User{UserID: userID, XrayUUID: userID}); err != nil {
		t.Fatalf("add sing-box fixture user: %v", err)
	}
	wire, err := json.Marshal(map[string]string{"method": statsSingboxMethod, "serverPsk": serverPSK})
	if err != nil {
		t.Fatal(err)
	}
	applyErr := a.ApplyInbound(serverPort, wire)
	deadline := time.Now().Add(15 * time.Second)
	for !a.Healthy() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !a.Healthy() {
		if applyErr != nil {
			t.Fatalf("sing-box SSM synchronization did not become healthy: %v", applyErr)
		}
		t.Fatal("sing-box SSM synchronization did not become healthy")
	}

	socksPort := statsTCPPort(t)
	clientConfig := filepath.Join(dir, "singbox-client.json")
	client := map[string]any{
		"log": map[string]any{"level": "warn"},
		"inbounds": []any{map[string]any{
			"type":        "socks",
			"listen":      "127.0.0.1",
			"listen_port": socksPort,
		}},
		"outbounds": []any{map[string]any{
			"type":        "shadowsocks",
			"server":      "127.0.0.1",
			"server_port": serverPort,
			"method":      statsSingboxMethod,
			"password":    serverPSK + ":" + core.DeriveSsPassword(userID, statsSingboxMethod),
		}},
	}
	config, err := json.Marshal(client)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientConfig, config, 0o600); err != nil {
		t.Fatal(err)
	}
	clientCtx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(clientCtx, bin, "run", "-c", clientConfig)
	log := statsLog(t, "singbox-client")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sing-box client: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitStatsListener(t, socksPort)
	echoAddr, stopEcho := startStatsEcho(t)
	t.Cleanup(stopEcho)
	return a, func() {
		t.Helper()
		if err := statsProxyRoundTrip(t, socksPort, echoAddr); err != nil {
			t.Fatalf("sing-box Shadowsocks loopback traffic: %v", err)
		}
	}
}

// The managed inbound can listen on all interfaces. Require an isolated
// network namespace, including when running this test outside CI.
func requireIsolatedStatsNetwork(t *testing.T) {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 1 || interfaces[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("requires a loopback-only network namespace")
	}
}
func serveStatsSingbox(t *testing.T, dir, nodeID, userID string) {
	t.Helper()
	requireIsolatedStatsNetwork(t)
	adapter, echo := startStatsSingbox(t, dir, userID)
	adapters := []core.CoreAdapter{adapter}
	var nativeEcho func()
	if os.Getenv("XRAY_BIN") != "" {
		native, send := prepareStatsShadowsocks(t, dir, userID)
		adapters = append(adapters, native)
		nativeEcho = send
	}
	s := newServerWith(t, adapters...)
	s.cfg.Payload.NodeID = nodeID
	s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
	server, address := startStatsHTTPS(t, s, dir)
	defer stopStatsHTTPS(t, server)
	writeStatsReady(t, dir, address)
	deadline := time.Now().Add(60 * time.Second)
	for i := 1; time.Now().Before(deadline); {
		if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
			return
		}
		marker := filepath.Join(dir, fmt.Sprintf("echo-%d", i))
		if _, err := os.Stat(marker); err == nil {
			echo()
			if nativeEcho != nil {
				nativeEcho()
				// Distinct byte counts make a swapped or repeated engine visible.
				if i == 1 {
					nativeEcho()
				}
			}
			if err = os.WriteFile(marker+".done", nil, 0600); err != nil {
				t.Fatal(err)
			}
			i++
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("missing stop marker")
}
