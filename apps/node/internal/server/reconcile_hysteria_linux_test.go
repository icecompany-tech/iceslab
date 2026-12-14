//go:build linux

package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/hysteria"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestReconcileUserWithServingNativeHysteria(t *testing.T) {
	bin := os.Getenv("HYSTERIA_BIN")
	if bin == "" {
		t.Skip("set HYSTERIA_BIN for the native Hysteria listener test")
	}
	recordFirewall(t)
	dir := t.TempDir()
	t.Chdir(dir)
	link := filepath.Join(dir, "hysteria")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	// Keep all three ports reserved while the config and certificate are
	// prepared.  Releasing an ephemeral port immediately after allocation and
	// only starting the native process several operations later lets another
	// package win the port on a busy CI runner; Hysteria then exits before its
	// statistics endpoint can become ready.
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := udp.LocalAddr().(*net.UDPAddr).Port
	statsLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		_ = udp.Close()
		t.Fatal(err)
	}
	authLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		_ = udp.Close()
		_ = statsLn.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = udp.Close()
		_ = statsLn.Close()
		_ = authLn.Close()
	}()
	statsAddr := statsLn.Addr().String()
	hy := hysteria.New(hysteria.Config{
		BinaryPath: link, ConfigPath: filepath.Join(dir, "config.yaml"), AuthCallbackPort: authLn.Addr().(*net.TCPAddr).Port,
		TrafficStatsListen: statsAddr, TrafficStatsSecret: "synthetic-stats",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s := newRevisionServer(t, filepath.Join(dir, "inbounds.json"), hy)
	cert, key := selfSignedPEM(t)
	cfg, err := json.Marshal(map[string]string{"tlsCertPem": cert, "tlsKeyPem": key})
	if err != nil {
		t.Fatal(err)
	}
	push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{{ID: "hy1", Protocol: "hysteria", Port: port, Config: cfg}}}
	s.applyPush(t.Context(), push)
	// The reservations cover the slow setup above; release them immediately
	// before the adapter binds the callback and native listeners.
	if err := udp.Close(); err != nil {
		t.Fatal(err)
	}
	if err := statsLn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := authLn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := hy.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := hy.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	// The stats endpoint belongs to the proxy subprocess, not the node's
	// callback server. Wait for the actual core that owns this configuration.
	client := http.Client{Timeout: 500 * time.Millisecond}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(8 * time.Second)
	for {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+statsAddr+"/traffic", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "synthetic-stats")
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("Hysteria's statistics service did not become ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	grant := scopedRevisionRequest(t, 1, "hy1")
	wantRevision(t, s, grant, 200)
	wantRevision(t, s, grant, 200)
	// A running process outlives the removal of its executable. Its existing
	// receipt must not hide loss of installation, even while Healthy is true.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if !hy.Healthy() || hy.Installed() {
		t.Fatal("expected running core with missing executable")
	}
	wantRevision(t, s, grant, 503)
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	wantRevision(t, s, grant, 200)

	// The native core only serves one listener. With two reported successes
	// it cannot prove either subset, even when the requested set contains both.
	push.Inbounds = append(push.Inbounds, dto.InboundDto{ID: "hy2", Protocol: "hysteria", Port: port, Config: cfg})
	s.applyPush(t.Context(), push)
	for i, ids := range [][]string{{"hy1"}, {"hy2"}, {"hy1", "hy2"}} {
		wantRevision(t, s, scopedRevisionRequest(t, int64(2+i), ids...), 503)
	}
	push.Inbounds = push.Inbounds[:1]
	s.applyPush(t.Context(), push)
	wantRevision(t, s, scopedRevisionRequest(t, 5, "hy1"), 200)
	wantRevision(t, s, revisionRequest(6, false), 200)
}
