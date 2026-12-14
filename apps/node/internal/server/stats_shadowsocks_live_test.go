//go:build linux

package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/shadowsocks"
)

const statsShadowsocksMethod = "2022-blake3-aes-128-gcm"

// startStatsShadowsocks starts the real xray-backed Shadowsocks adapter and
// leaves one authenticated SOCKS client alive. The initial loopback echo
// exchange is deliberately the only traffic setup performs; callers can then
// read stats through the normal panel path without a preliminary GetStats.
func startStatsShadowsocks(t *testing.T, dir, userID string) core.CoreAdapter {
	adapter, echo := prepareStatsShadowsocks(t, dir, userID)
	echo()
	return adapter
}

func prepareStatsShadowsocks(t *testing.T, dir, userID string) (core.CoreAdapter, func()) {
	t.Helper()
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		t.Skip("set XRAY_BIN for the native Shadowsocks stats fixture")
	}

	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	serverPSK := base64.StdEncoding.EncodeToString(key[:])
	serverPort := statsTCPPort(t)
	apiPort := statsTCPPort(t)
	serverConfig := filepath.Join(dir, "shadowsocks-server.json")
	adapter := shadowsocks.New(shadowsocks.Config{
		BinaryPath: bin,
		ConfigPath: serverConfig,
		Inbound: shadowsocks.InboundConfig{
			Tag:        "stats-ss",
			ListenHost: "127.0.0.1",
			ListenPort: serverPort,
			Method:     statsShadowsocksMethod,
			ServerPSK:  serverPSK,
			ApiPort:    apiPort,
		},
	}, slog.New(slog.NewTextHandler(statsLog(t, "shadowsocks-server"), nil)))
	if err := adapter.AddUser(core.User{UserID: userID, XrayUUID: userID}); err != nil {
		t.Fatalf("add Shadowsocks fixture user: %v", err)
	}
	if err := adapter.Start(t.Context()); err != nil {
		t.Fatalf("start Shadowsocks adapter: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Stop(context.Background()) })
	waitStatsListener(t, apiPort)

	socksPort := statsTCPPort(t)
	clientConfig := filepath.Join(dir, "shadowsocks-client.json")
	client := map[string]any{
		"log": map[string]any{"loglevel": "warning", "access": "none"},
		"inbounds": []any{map[string]any{
			"tag":      "stats-socks",
			"listen":   "127.0.0.1",
			"port":     socksPort,
			"protocol": "socks",
			"settings": map[string]any{"udp": false},
		}},
		"outbounds": []any{map[string]any{
			"protocol": "shadowsocks",
			"settings": map[string]any{"servers": []any{map[string]any{
				"address":  "127.0.0.1",
				"port":     serverPort,
				"method":   statsShadowsocksMethod,
				"password": serverPSK + ":" + core.DeriveSsPassword(userID, statsShadowsocksMethod),
			}}},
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
	log := statsLog(t, "shadowsocks-client")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Shadowsocks client: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitStatsListener(t, socksPort)
	echoAddr, stopEcho := startStatsEcho(t)
	t.Cleanup(stopEcho)
	return adapter, func() {
		t.Helper()
		if err := statsProxyRoundTrip(t, socksPort, echoAddr); err != nil {
			t.Fatalf("Shadowsocks loopback traffic: %v", err)
		}
	}
}
