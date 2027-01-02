//go:build linux

package xray

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// SHA256 of the xray member in the pinned Xray 26.3.27 Linux amd64 ZIP.
const sharedSourceXraySHA256 = "8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed"

// TestLiveSharedSourceRenderer exercises the rendered drawing over real
// loopback TCP. It does not change or call the single-owner admission path.
func TestLiveSharedSourceRenderer(t *testing.T) {
	if os.Getenv("ICESLAB_SHARED_SOURCE_LIVE") != "1" {
		t.Skip("opt-in: requires private user/net namespaces and pinned Xray 26.3.27")
	}
	verifyXHTTPLiveIsolation(t)
	verifySharedSourceLoopback(t)
	if os.Getenv("ICESLAB_XHTTP_XRAY_SHA256") != sharedSourceXraySHA256 {
		t.Fatal("the launcher did not supply the pinned Xray payload SHA256")
	}
	bin := verifyXHTTPLiveBinary(t)
	versionCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	version, err := exec.CommandContext(versionCtx, bin, "version").Output()
	cancel()
	if err != nil || !strings.HasPrefix(string(version), "Xray 26.3.27 ") {
		t.Fatal("the verified payload did not identify itself as Xray 26.3.27")
	}

	const marker = "shared-source-marker:"
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, "invalid peer address", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, marker+ip)
	}))
	t.Cleanup(target.Close)
	targetAddr := target.Listener.Addr().String()
	if ip, _, err := net.SplitHostPort(targetAddr); err != nil || ip != "127.0.0.1" {
		t.Fatal("the marker requires an IPv4 loopback listener")
	}

	listenPort, apiPort := freePort(t), freePort(t)
	inbounds := []InboundConfig{{ID: sharedSourceBinding, Tag: "live-shared-vless", ListenHost: "127.0.0.1",
		ListenPort: listenPort, Subprotocol: "vless", Security: "none"}}
	ips := [...]string{sharedSourcePoolIP, sharedSourcePoolIP, sharedSourceSecondIP}
	var members []xrayClient
	for i, u := range sharedSourceUsers {
		members = append(members, xrayClient{Email: u.UserID, ID: u.XrayUUID, Inbounds: sharedSourceBinding, SourceIPv4: ips[i]})
	}
	server := func(phase string, clients []xrayClient) func() {
		t.Helper()
		cfg, err := renderMultiConfig(inbounds, clients, nil, apiPort, nil,
			&dto.DnsCfg{Servers: []dto.DnsServer{{Address: "127.0.0.1"}}})
		if err != nil {
			t.Fatal("could not render the synthetic shared binding")
		}
		return startSharedSourceCore(t, bin, phase, cfg, listenPort)
	}
	stop := server("initial-server", members)
	var socks [len(sharedSourceUsers)]int
	for i, u := range sharedSourceUsers {
		socks[i] = freePort(t)
		cfg := fmt.Sprintf(`{
  "log":{"loglevel":"none"},
  "inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"socks","settings":{"udp":false}}],
  "outbounds":[{"protocol":"vless",
    "settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]},
    "streamSettings":{"network":"raw","security":"none"}}]
}`, socks[i], listenPort, u.XrayUUID)
		startSharedSourceCore(t, bin, fmt.Sprintf("client-%d", i+1), []byte(cfg), socks[i])
	}
	assertClient := func(i int) {
		t.Helper()
		got, err := getThroughSocks(socks[i], targetAddr)
		if err != nil || got != marker+ips[i] {
			t.Fatalf("marker did not observe the expected TCP source for client %d", i+1)
		}
		t.Logf("client %d reached the marker from %s", i+1, ips[i])
	}
	for i := range socks {
		assertClient(i)
	}
	stop()
	server("rebuilt-server", members[1:])
	assertClient(1)
	assertClient(2)
	if !waitListening(net.JoinHostPort("127.0.0.1", fmt.Sprint(socks[0])), time.Second) {
		t.Fatal("the revoked client's local SOCKS process must still be alive")
	}
	before := hits.Load()
	if _, err := socksGet(socks[0], targetAddr); err == nil || hits.Load() != before {
		t.Fatal("the withdrawn VLESS credential still reached the HTTP marker")
	}
	t.Log("revoked client refused with no HTTP marker hit")
	assertClient(1)
	assertClient(2)
}

func startSharedSourceCore(t *testing.T, bin, name string, raw []byte, listenPort int) func() {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatalf("cannot write %s fixture", name)
	}
	validateCtx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	err := validateConfig(validateCtx, defaultRunCmd, bin, raw)
	cancel()
	if err != nil {
		t.Fatalf("pinned Xray refused the %s config", name)
	}
	cmd := exec.CommandContext(t.Context(), bin, "run", "-c", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("cannot start the %s fixture", name)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	stop := sync.OnceFunc(func() {
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("the %s fixture did not exit", name)
		}
	})
	t.Cleanup(stop)
	addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(listenPort))
	if !waitListening(addr, 3*time.Second) {
		t.Fatalf("the %s fixture did not start listening", name)
	}
	return stop
}

func verifySharedSourceLoopback(t *testing.T) {
	t.Helper()
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Fatal("loopback interface unavailable")
	}
	addrs, err := lo.Addrs()
	if err != nil {
		t.Fatal("cannot inspect loopback addresses")
	}
	required := map[string]bool{"127.0.0.1/8": false, sharedSourcePoolIP + "/32": false, sharedSourceSecondIP + "/32": false}
	for _, addr := range addrs {
		name := addr.String()
		if name == "::1/128" {
			continue
		}
		if _, ok := required[name]; !ok {
			t.Fatal("unexpected address in the shared-source namespace")
		}
		required[name] = true
	}
	for _, found := range required {
		if !found {
			t.Fatal("the namespace is missing a required IPv4 loopback address")
		}
	}
	for _, family := range []string{"-4", "-6"} {
		raw, err := exec.CommandContext(t.Context(), "ip", "-j", family, "route", "show", "table", "all").Output()
		var routes []struct{ Dst, Dev, Gateway string }
		if err != nil || json.Unmarshal(raw, &routes) != nil || routes == nil {
			t.Fatal("cannot inspect all routes in the shared-source namespace")
		}
		for _, route := range routes {
			switch route.Dst {
			case "127.0.0.0/8", "127.0.0.1", "127.255.255.255", "::1", sharedSourcePoolIP, sharedSourceSecondIP:
				if route.Dev == "lo" && route.Gateway == "" {
					continue
				}
			}
			t.Fatal("unexpected route in the shared-source namespace")
		}
	}
}
