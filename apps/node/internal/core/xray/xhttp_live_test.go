//go:build linux

package xray

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

// TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions requires a disposable
// user and network namespace containing only an up loopback. Set
// ICESLAB_XHTTP_LIVE=1, the parent namespace IDs, XRAY_BIN, and the SHA256 of
// that executable obtained from the pinned release asset before launch.
func TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions(t *testing.T) {
	if os.Getenv("ICESLAB_XHTTP_LIVE") != "1" {
		t.Skip("opt-in: requires isolated loopback and pinned Xray 26.3.27")
	}
	verifyXHTTPLiveIsolation(t)
	bin := verifyXHTTPLiveBinary(t)

	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("cannot generate test REALITY identity")
	}
	private := base64.RawURLEncoding.EncodeToString(key.Bytes())
	public := base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	const (
		inboundID = "aaaaaaaa-1111-4000-8000-000000000001"
		clientID  = "55555555-5555-4555-8555-555555555555"
		sni       = "xhttp-sni.example.test"
		host      = "xhttp-host.example.test"
		path      = "/fixture-xhttp"
		mode      = "packet-up"
		shortID   = "0123456789abcdef"
		marker    = "through-live-xhttp"
	)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, marker)
	}))
	t.Cleanup(target.Close)
	port, api, socks := freePort(t), freePort(t), freePort(t)
	if port == api || port == socks || api == socks {
		t.Fatal("fixture ports must be distinct")
	}
	dir := t.TempDir()
	a := New(Config{
		ConfigPath: filepath.Join(dir, "server.json"), BinaryPath: bin,
		Inbound: InboundConfig{ApiPort: api, ListenHost: "127.0.0.1"},
	}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.Stop(ctx); err != nil {
			t.Error("cannot stop test Xray adapter")
		}
	})
	if a.CoreVersion() != "26.3.27" || a.Start(t.Context()) != nil {
		t.Fatal("cannot start adapter with Xray 26.3.27")
	}
	if err := a.AddUser(core.User{UserID: "xhttp-fixture", XrayUUID: clientID}); err != nil {
		t.Fatal("cannot register synthetic XHTTP client")
	}
	wire := xrayInboundCfgWire{
		InboundID: inboundID, Network: "xhttp", Path: path, Host: host, XhttpMode: mode,
		RealityMode: "self-steal", RealityServerNames: []string{sni},
		RealityPrivateKey: private, RealityShortIDs: []string{shortID},
	}
	apply := func(w xrayInboundCfgWire) error {
		t.Helper()
		raw, err := json.Marshal(w)
		if err != nil {
			t.Fatal("cannot encode synthetic inbound")
		}
		return a.ApplyInbound(port, raw)
	}
	if err := apply(wire); err != nil {
		t.Fatal("cannot apply the synthetic XHTTP inbound")
	}
	readServer := func(t *testing.T) []byte {
		t.Helper()
		raw, err := os.ReadFile(a.cfg.ConfigPath)
		if err != nil {
			t.Fatal("cannot read the published XHTTP config")
		}
		return raw
	}
	before := readServer(t)
	var cfg struct {
		Inbounds []struct {
			Listen string
			Port   int
			Stream struct {
				Network, Security string
				Sockopt           map[string]int
				XHTTPSettings     struct{ Path, Host, Mode string }
				RealitySettings   struct{ ServerNames, ShortIDs []string }
			} `json:"streamSettings"`
		}
	}
	if err := json.Unmarshal(before, &cfg); err != nil {
		t.Fatal("cannot decode the published XHTTP config")
	}
	found := false
	for _, in := range cfg.Inbounds {
		if in.Port != port {
			continue
		}
		stream := in.Stream
		found = true
		if in.Listen != "127.0.0.1" || stream.Network != "xhttp" || stream.Security != "reality" ||
			stream.XHTTPSettings.Path != path || stream.XHTTPSettings.Host != host || stream.XHTTPSettings.Mode != mode ||
			!slices.Equal(stream.RealitySettings.ServerNames, []string{sni}) || !slices.Equal(stream.RealitySettings.ShortIDs, []string{shortID}) {
			t.Fatal("published transport or REALITY settings differ from the fixture")
		}
		for field, want := range map[string]int{"tcpUserTimeout": 120000, "tcpKeepAliveIdle": 120, "tcpKeepAliveInterval": 30} {
			if stream.Sockopt[field] != want {
				t.Fatalf("published XHTTP sockopt differs for %s", field)
			}
		}
	}
	if !found {
		t.Fatal("published config lacks the XHTTP inbound")
	}

	clientCfg := fmt.Sprintf(`{
	  "log":{"loglevel":"none"},
	  "inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"socks","settings":{"udp":false}}],
	  "outbounds":[{"protocol":"vless",
	    "settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]},
	    "streamSettings":{"network":"xhttp","security":"reality",
	      "xhttpSettings":{"path":%q,"host":%q,"mode":%q},
	      "realitySettings":{"serverName":%q,"publicKey":%q,"shortId":%q,"fingerprint":"chrome"}}
	  }]
	}`, socks, port, clientID, path, host, mode, sni, public, shortID)
	clientPath := filepath.Join(dir, "client.json")
	if err := os.WriteFile(clientPath, []byte(clientCfg), 0o600); err != nil {
		t.Fatal("cannot write synthetic client config")
	}
	child := exec.CommandContext(t.Context(), bin, "run", "-c", clientPath)
	child.Stdout, child.Stderr = io.Discard, io.Discard
	if err := child.Start(); err != nil {
		t.Fatal("cannot start separate XHTTP client")
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if got, err := getThroughSocks(socks, target.Listener.Addr().String()); err != nil || got != marker {
		t.Fatal("the XHTTP/REALITY client did not reach the loopback marker")
	}
	a.mu.Lock()
	running := a.proc
	a.mu.Unlock()
	if running == nil || running.PID() == 0 {
		t.Fatal("adapter has no running server")
	}
	serverPID := running.PID()
	t.Log("live marker received with the published XHTTP sockopt values 120000/120/30")

	for _, tc := range []struct {
		field       string
		breakOption func(*xrayInboundCfgWire)
	}{
		{"tcpUserTimeout", func(w *xrayInboundCfgWire) { w.TCPUserTimeout = new(119999) }},
		{"tcpKeepAliveIdle", func(w *xrayInboundCfgWire) { w.TCPKeepAliveIdle = new(119) }},
		{"tcpKeepAliveInterval", func(w *xrayInboundCfgWire) { w.TCPKeepAliveInterval = new(29) }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			bad := wire
			tc.breakOption(&bad)
			err := apply(bad)
			if err == nil || !strings.Contains(err.Error(), "sockopt."+tc.field) ||
				strings.Contains(err.Error(), private) || strings.Contains(err.Error(), public) {
				t.Fatal("expected a refusal naming the invalid option without key material")
			}
			a.mu.Lock()
			untouched := a.proc == running
			a.mu.Unlock()
			if !untouched || running.PID() != serverPID || !bytes.Equal(before, readServer(t)) {
				t.Fatal("refused update changed the working server or its config")
			}
			if got, err := socksGet(socks, target.Listener.Addr().String()); err != nil || got != marker {
				t.Fatal("existing client did not reach the marker after refusal")
			}
		})
	}
}

func verifyXHTTPLiveIsolation(t *testing.T) {
	t.Helper()
	for _, kind := range []string{"user", "net"} {
		parent := os.Getenv("ICESLAB_XHTTP_PARENT_" + strings.ToUpper(kind) + "_NS")
		active, err := os.Readlink("/proc/self/ns/" + kind)
		if err != nil || !regexp.MustCompile(`^`+kind+`:\[[0-9]+\]$`).MatchString(parent) || active == parent {
			t.Fatal("requires both user and network namespaces distinct from the launcher")
		}
	}
	uidMap, err := os.ReadFile("/proc/self/uid_map")
	fields := strings.Fields(string(uidMap))
	if err != nil || os.Geteuid() != 0 || len(fields) != 3 || fields[0] != "0" || fields[1] == "0" || fields[2] != "1" {
		t.Fatal("requires a single non-root host UID mapped to child root")
	}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" || ifaces[0].Flags&net.FlagUp == 0 {
		t.Fatal("requires exactly one interface with loopback up")
	}
	for _, family := range []string{"-4", "-6"} {
		raw, err := exec.CommandContext(t.Context(), "ip", "-j", family, "route", "show", "table", "all").Output()
		var routes []struct{ Dst string }
		if err != nil || json.Unmarshal(raw, &routes) != nil || routes == nil {
			t.Fatal("cannot verify the isolated routing table")
		}
		for _, route := range routes {
			if route.Dst == "default" || route.Dst == "0.0.0.0/0" || route.Dst == "::/0" {
				t.Fatal("default route present in test namespace")
			}
		}
	}
}

func verifyXHTTPLiveBinary(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("XRAY_BIN")
	if !filepath.IsAbs(bin) {
		t.Fatal("XRAY_BIN must be an absolute executable path")
	}
	f, err := os.Open(bin)
	if err != nil {
		t.Fatal("cannot open the verified Xray binary")
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("close verified Xray binary: %v", err)
		}
	}()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil || hex.EncodeToString(sum.Sum(nil)) != os.Getenv("ICESLAB_XHTTP_XRAY_SHA256") {
		t.Fatal("Xray executable does not match the pinned release payload")
	}
	return bin
}
