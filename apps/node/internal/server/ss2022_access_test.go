//go:build linux

package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/shadowsocks"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/singbox"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const accessSSMethod = "2022-blake3-aes-128-gcm"

func freeAccessPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func startGrantedSSClient(t *testing.T, bin, serverKey, userKey string, port int) *http.Client {
	t.Helper()
	local := freeAccessPort(t)
	cfg := fmt.Sprintf(`{"inbounds":[{"type":"socks","listen":"127.0.0.1","listen_port":%d}],"outbounds":[{"type":"shadowsocks","server":"127.0.0.1","server_port":%d,"method":%q,"password":%q}]}`,
		local, port, accessSSMethod, serverKey+":"+core.DeriveSsPassword(userKey, accessSSMethod))
	file := filepath.Join(t.TempDir(), "authorized-client.json")
	if err := os.WriteFile(file, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "run", "-c", file)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: fmt.Sprintf("127.0.0.1:%d", local)}), DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: time.Second}
}

func requireGrantedSS(t *testing.T, c *http.Client, target string) {
	t.Helper()
	for deadline := time.Now().Add(7 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
		res, err := c.Get(target)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err == nil && string(body) == "granted" {
			return
		}
	}
	t.Fatal("authorized client could not reach the loopback service")
}

func requireClosedSS(t *testing.T, file string, port int) {
	t.Helper()
	blob, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Inbounds []struct {
			Port       int `json:"port"`
			ListenPort int `json:"listen_port"`
		}
	}
	if err := json.Unmarshal(blob, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, in := range cfg.Inbounds {
		if in.Port == port || in.ListenPort == port {
			t.Fatal("closed listener remains in persisted config")
		}
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	tcp, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal("TCP port remains occupied", err)
	}
	defer tcp.Close()
	udp, err := net.ListenPacket("udp4", addr)
	if err != nil {
		t.Fatal("UDP port remains occupied", err)
	}
	udp.Close()
}

// Positive client traffic uses a normal granted key. To check a revocation,
// assert absence of the configured port and claim both sockets in the OS.
func TestSS2022ReconciledListenersWithPinnedEngines(t *testing.T) {
	clientBin := os.Getenv("SINGBOX_BIN")
	if clientBin == "" {
		t.Skip("set SINGBOX_BIN for pinned-engine verification")
	}
	oldAllow := fwAllow
	fwAllow = func(context.Context, *slog.Logger, int, string) {}
	t.Cleanup(func() { fwAllow = oldAllow })
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "granted") }))
	defer target.Close()
	for _, engine := range []dto.EngineName{"xray", "singbox"} {
		t.Run(string(engine), func(t *testing.T) {
			port, api := freeAccessPort(t), freeAccessPort(t)
			file := filepath.Join(t.TempDir(), "core.json")
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			var a core.CoreAdapter
			if engine == "xray" {
				bin := os.Getenv("XRAY_BIN")
				if bin == "" {
					t.Skip("set XRAY_BIN for native SS2022")
				}
				a = shadowsocks.New(shadowsocks.Config{BinaryPath: bin, ConfigPath: file, Inbound: shadowsocks.InboundConfig{ListenHost: "127.0.0.1", ApiPort: api}}, logger)
			} else {
				a = singbox.New(singbox.Config{Protocol: "shadowsocks", BinaryPath: clientBin, ConfigPath: file}, logger)
			}
			if err := a.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { a.Stop(context.Background()) })
			s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), a)
			s.owners = nil
			s.accepted = nil
			makeBinding := func(id string, p int) (dto.InboundDto, string) {
				var secret [16]byte
				rand.Read(secret[:])
				psk := base64.StdEncoding.EncodeToString(secret[:])
				cfg, _ := json.Marshal(map[string]string{"method": accessSSMethod, "serverPsk": psk})
				return dto.InboundDto{ID: id, Protocol: "shadowsocks", Engine: engine, Port: p, Config: cfg}, psk
			}
			main, psk := makeBinding("main", port)
			push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{main}}
			const userKey = "11111111-1111-4111-8111-111111111111"
			change := func(id string, rev int64, binding string) {
				var add json.RawMessage
				if binding != "" {
					ids := []string{binding}
					add, _ = json.Marshal(dto.AddUserRequest{UserID: id, Username: "sample", Credentials: dto.ProtocolCredentials{XrayUUID: userKey}, InboundIDs: &ids})
				}
				raw, _ := json.Marshal(reconcileRequest{UserID: id, Revision: rev, Add: add})
				wantRevision(t, s, string(raw), 200)
			}
			var neighbor *http.Client
			if engine == "singbox" {
				p := freeAccessPort(t)
				binding, key := makeBinding("neighbor", p)
				push.Inbounds = append(push.Inbounds, binding)
				neighbor = startGrantedSSClient(t, clientBin, key, userKey, p)
			}
			apply := func() {
				n, failed, _ := s.applyPush(context.Background(), push)
				if failed != 0 || n != len(push.Inbounds) {
					t.Fatalf("applied %d, failed %d", n, failed)
				}
			}
			apply()
			requireClosedSS(t, file, port)
			if neighbor != nil {
				change("abcdef00-0000-4000-8000-000000000002", 1, "neighbor")
				requireGrantedSS(t, neighbor, target.URL)
			}
			client := startGrantedSSClient(t, clientBin, psk, userKey, port)
			change(revisionTestID, 1, "main")
			requireGrantedSS(t, client, target.URL)
			change(revisionTestID, 2, "")
			requireClosedSS(t, file, port)
			apply()
			requireClosedSS(t, file, port)
			if neighbor != nil {
				requireGrantedSS(t, neighbor, target.URL)
			}
			if engine == "xray" {
				until := time.Now().Add(3 * time.Second)
				for {
					c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", api), 100*time.Millisecond)
					if err == nil {
						c.Close()
						break
					}
					if time.Now().After(until) {
						t.Fatal("loopback management listener missing")
					}
					time.Sleep(25 * time.Millisecond)
				}
			}
			change(revisionTestID, 3, "main")
			requireGrantedSS(t, client, target.URL)
		})
	}
}
