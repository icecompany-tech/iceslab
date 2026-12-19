package server

import (
	"context"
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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// Each client profile is issued for one local user and direction. The two
// loopback origins identify the actual exit, independently of the agent ACK.
func TestEntryRoutingWithLocalVLESSClients(t *testing.T) {
	for _, mode := range []string{"legacy", "handover"} {
		t.Run(mode, func(t *testing.T) { testLocalEntry(t, mode) })
	}
}

func testLocalEntry(t *testing.T, mode string) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		t.Skip("set XRAY_BIN to exercise the local Xray data plane")
	}
	chainBin := os.Getenv("SINGBOX_BIN")
	if mode == "handover" && chainBin == "" {
		t.Skip("set SINGBOX_BIN to exercise handover")
	}
	dir := t.TempDir()
	port := revisionTCPPort(t)
	cfg := xray.Config{BinaryPath: bin, ConfigPath: filepath.Join(dir, "xray.json"), Inbound: xray.InboundConfig{ApiPort: revisionTCPPort(t), ListenHost: "127.0.0.1"}}
	start := func() (*Server, *xray.Adapter) {
		a := xray.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		s := newServerWith(t, a)
		if mode == "handover" {
			s.cfg.Chain = chain.New(chain.Config{BinaryPath: chainBin, ConfigPath: filepath.Join(dir, "chain.json"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
			t.Cleanup(func() { _ = s.cfg.Chain.Apply(context.Background(), nil) })
		}
		s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
		s.revisions = newUserRevisionStore(s.cfg.InboundsStorePath)
		t.Cleanup(func() { _ = a.Stop(context.Background()) })
		return s, a
	}
	s, a := start()
	var exits []map[string]any
	var origins []string
	for i, marker := range []string{"west", "east"} {
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, marker) }))
		t.Cleanup(origin.Close)
		origins = append(origins, origin.URL)
		exits = append(exits, map[string]any{"tag": fmt.Sprintf("cascade-link-out-d%d-0", i+1), "protocol": "freedom", "settings": map[string]any{"redirect": origin.Listener.Addr().String()}})
	}
	ids := []string{entryBinding}
	rulesFor := func(west, east []string) []json.RawMessage {
		rules := testEntryRules(west, east)
		if mode == "handover" {
			for i, raw := range rules {
				for j := 1; j <= 2; j++ {
					raw = json.RawMessage(strings.ReplaceAll(string(raw), fmt.Sprintf("cascade-link-out-d%d-0", j), fmt.Sprintf("cascade-link-out-chain-d%d", j)))
				}
				rules[i] = raw
			}
		}
		return rules
	}
	initial := rulesFor([]string{entryBob}, []string{entryBob})
	push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{{ID: entryBinding, Name: "test", Protocol: "xray", Port: port, Config: entryJSON(map[string]string{"inboundId": entryBinding, "security": "none", "subprotocol": "vless"})}}, Cascade: &dto.NodeCascade{Engine: "xray", Fragments: entryJSON(map[string]any{"inbounds": []any{}, "outbounds": exits, "routingRules": initial})}}
	if mode == "handover" {
		push.Chain = localHandover(t, origins, map[string]any{"inbounds": []any{}, "routingRules": initial})
		push.Cascade = nil
	}
	entryCall(t, s, "/applyInbounds", push, "", 200)
	b := dto.AddUserRequest{UserID: entryBob, Username: "bob", Credentials: dto.ProtocolCredentials{XrayUUID: entryBob}, InboundIDs: &ids}
	entryCall(t, s, "/addUser", b, "", 200)
	clients := entryClients(t, bin, port)
	check := func(profile int, want string) {
		t.Helper()
		// Port 1 is a loopback-only destination. Only the selected freedom
		// redirect can produce a marker from either of the two test origins.
		dest := "http://127.0.0.1:1"
		if mode == "handover" {
			dest = origins[profile%2]
		}
		deadline := time.Now().Add(5 * time.Second)
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		for {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, dest+"/marker", nil)
			if err != nil {
				t.Fatalf("profile %d: building request: %v", profile, err)
			}
			resp, err := clients[profile].Do(req)
			if err != nil {
				if want == "" {
					return
				}
				t.Fatalf("profile %d: %v", profile, err)
			}
			got, readErr := io.ReadAll(io.LimitReader(resp.Body, 1024))
			_ = resp.Body.Close()
			if want == "" && resp.StatusCode >= 400 {
				return
			}
			if readErr != nil {
				t.Fatalf("profile %d: reading response: %v", profile, readErr)
			}
			if ctx.Err() != nil {
				t.Fatalf("profile %d: request deadline exceeded", profile)
			}
			if want != "" && resp.StatusCode == http.StatusOK && string(got) == want {
				return
			}
			// A live Xray user/config update can briefly answer 407 while the
			// new VLESS profile is being installed. Do not turn that bounded
			// transition into a flaky failure, but never accept it as success.
			if resp.StatusCode != http.StatusProxyAuthRequired || time.Now().After(deadline) {
				t.Fatalf("profile %d expected %q, HTTP %d marker %q", profile, want, resp.StatusCode, got)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	check(2, "west")
	check(3, "east")
	grant := rulesFor([]string{entryBob}, []string{entryAlice, entryBob})
	first := entryRequestFor(t, s, entryAlice, entryAlice, 10, ids, grant)
	entryCall(t, s, "/reconcileEntryUser", first, "", 200)
	check(0, "")
	check(1, "east")
	check(2, "west")
	check(3, "east")
	moved := rulesFor([]string{entryAlice, entryBob}, []string{entryBob})
	next := entryRequestFor(t, s, entryAlice, entryAlice, 11, ids, moved)
	entryCall(t, s, "/reconcileEntryUser", next, "", 200)
	check(0, "west")
	check(1, "")
	check(2, "west")
	check(3, "east")
	entryCall(t, s, "/reconcileEntryUser", first, "", 409)
	epoch := rosterEpoch(t, s, true)
	st, err := readStored(s.cfg.InboundsStorePath)
	if err != nil {
		t.Fatal(err)
	}
	compatible := st.ApplyInboundsRequest
	entryCall(t, s, "/applyInbounds", compatible, "", 200)
	if rosterEpoch(t, s, true) != epoch {
		t.Fatal("equivalent push changed roster epoch")
	}
	removed := compatible
	removed.Inbounds = nil
	entryCall(t, s, "/applyInbounds", removed, "", 409)
	changed := compatible
	changed.Inbounds = append([]dto.InboundDto(nil), compatible.Inbounds...)
	changed.Inbounds[0].Port++
	entryCall(t, s, "/applyInbounds", changed, "", 409)
	if _, err := s.entryView(); err != nil {
		t.Fatal(err)
	}
	check(0, "west")
	check(1, "")
	check(2, "west")
	check(3, "east")
	if err := a.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.cfg.Chain != nil {
		if err := s.cfg.Chain.Apply(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}
	restored, _ := start()
	if rosterEpoch(t, restored, true) == epoch {
		t.Fatal("agent restart reused a prior process epoch")
	}
	restored.restoreFromStore(context.Background())
	// User credentials are rebuilt by the ordinary recovery worker on boot.
	again := entryRequestFor(t, restored, entryAlice, entryAlice, 11, ids, moved)
	entryCall(t, restored, "/reconcileEntryUser", again, "", 200)
	bob := entryRequestFor(t, restored, entryBob, entryBob, 12, ids, moved)
	entryCall(t, restored, "/reconcileEntryUser", bob, "", 200)
	check(0, "west")
	check(1, "")
	check(2, "west")
	check(3, "east")
}

func localHandover(t *testing.T, origins []string, fragments map[string]any) *dto.NodeChain {
	t.Helper()
	var in, exits, rules []map[string]any
	var socks []dto.ChainSocks
	for i, origin := range origins {
		marker, _ := url.Parse(origin)
		wantPort, err := strconv.Atoi(marker.Port())
		if err != nil {
			t.Fatal(err)
		}
		port := revisionTCPPort(t)
		tag := fmt.Sprintf("socks%d", i+1)
		socks = append(socks, dto.ChainSocks{Tag: i + 1, Port: port})
		in = append(in, map[string]any{"type": "socks", "tag": tag, "listen": "127.0.0.1", "listen_port": port, "users": []any{map[string]string{"username": "fixture", "password": "fixture"}}})
		rules = append(rules, map[string]any{"inbound": []string{tag}, "port": []int{wantPort}, "action": "route", "outbound": "direct"})
		exits = append(exits, map[string]any{"tag": fmt.Sprintf("cascade-link-out-chain-d%d", i+1), "protocol": "socks", "settings": map[string]any{"servers": []any{map[string]any{"address": "127.0.0.1", "port": port, "users": []any{map[string]string{"user": "fixture", "pass": "fixture"}}}}}})
	}
	rules = append(rules, map[string]any{"action": "reject"})
	conf := entryJSON(map[string]any{"inbounds": in, "outbounds": []any{map[string]any{"type": "direct", "tag": "direct"}}, "route": map[string]any{"rules": rules}})
	fragments["outbounds"] = exits
	return &dto.NodeChain{Engine: "singbox", Config: conf, Socks: socks, SocksPassword: "fixture", UserCore: &dto.ChainUserCore{Engine: "xray", Fragments: entryJSON(fragments)}}
}

func entryClients(t *testing.T, bin string, port int) []*http.Client {
	t.Helper()
	var in, out, rules []map[string]any
	var clients []*http.Client
	for _, user := range []string{entryAlice, entryBob} {
		for dir := 1; dir <= 2; dir++ {
			tag := strconv.Itoa(len(clients) + 1)
			// The third UUID group is the route value in the issued profile.
			profile := user[:14] + fmt.Sprintf("%04x", dir) + user[18:]
			local := revisionTCPPort(t)
			in = append(in, map[string]any{"tag": tag, "listen": "127.0.0.1", "port": local, "protocol": "http", "settings": map[string]any{}})
			out = append(out, map[string]any{"tag": "out-" + tag, "protocol": "vless", "settings": map[string]any{"vnext": []any{map[string]any{"address": "127.0.0.1", "port": port, "users": []any{map[string]any{"id": profile, "encryption": "none"}}}}}})
			rules = append(rules, map[string]any{"type": "field", "inboundTag": []string{tag}, "outboundTag": "out-" + tag})
			uri := url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(local))}
			clients = append(clients, &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(&uri), DisableKeepAlives: true}})
		}
	}
	path := filepath.Join(t.TempDir(), "clients.json")
	if err := os.WriteFile(path, entryJSON(map[string]any{"inbounds": in, "outbounds": out, "routing": map[string]any{"rules": rules}}), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "run", "-c", path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(in[0]["port"].(int))), 100*time.Millisecond)
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("local Xray client was not ready")
		}
		time.Sleep(25 * time.Millisecond)
	}
	return clients
}
