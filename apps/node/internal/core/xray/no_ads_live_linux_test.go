//go:build linux

package xray

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// Exercise the node's real policy renderer and Xray. Two loopback source
// addresses model the exits; neither a public IP nor an upstream is tested.
func requireNoAdsIsolation(t *testing.T) {
	t.Helper()
	if os.Getenv("ICESLAB_NO_ADS_LAB") != "1" {
		t.Skip("requires isolated no-ads runner")
	}
	ns, err := os.Readlink("/proc/self/ns/net")
	ifaces, e := net.Interfaces()
	if err != nil || e != nil || os.Getenv("ICESLAB_NO_ADS_PARENT") == "" || ns == os.Getenv("ICESLAB_NO_ADS_PARENT") || len(ifaces) != 1 || ifaces[0].Name != "lo" {
		t.Fatal("missing loopback isolation")
	}
}

func TestNoAdsParallelRoutes(t *testing.T) {
	requireNoAdsIsolation(t)
	for _, mode := range []string{"both", "special-missing", "base-missing", "restored"} {
		checkNoAdsPaths(t, mode)
	}
}

func checkNoAdsPaths(t *testing.T, mode string) {
	t.Helper()
	const special = "cascade-link-out-chain-d2"
	const base = "cascade-link-out-chain-d1"
	const google = "video.google.test"
	const ordinary = "control.test"
	const other = "youtube.test"
	const direct = "direct.invalid"
	fragment := &CascadeFragments{}
	add := func(tag, ip string) {
		raw, err := json.Marshal(map[string]any{"tag": tag, "protocol": "freedom", "sendThrough": ip, "settings": map[string]any{"domainStrategy": "UseIPv4"}})
		if err != nil {
			t.Fatal("encode synthetic leg")
		}
		fragment.Outbounds = append(fragment.Outbounds, raw)
	}
	if mode != "special-missing" {
		add(special, "127.0.0.3")
	}
	if mode != "base-missing" {
		add(base, "127.0.0.2")
	}
	policy := []dto.NodePolicyRule{
		{Match: dto.NodePolicyMatch{Domain: []string{"domain:google.test", "domain:youtube.test", "full:gstatic.test"}}, Action: dto.NodePolicyAction{Kind: dto.PolicyActionCascade, Exit: special, Users: []string{alice.Login}}},
		{Match: dto.NodePolicyMatch{Domain: []string{"domain:test"}}, Action: dto.NodePolicyAction{Kind: dto.PolicyActionCascade, Exit: base, Users: []string{alice.Login, bob.Login}}},
	}
	port, api := freePort(t), freePort(t)
	for api == port {
		api = freePort(t)
	}
	in := plainIn("socks", port)
	in.ListenHost = "127.0.0.1"
	var report *dto.PolicyDrawn
	blob, err := renderMultiConfigInto([]InboundConfig{in}, []xrayClient{alice, bob}, fragment, api, policy, &dto.DnsCfg{Servers: []dto.DnsServer{{Address: "127.0.0.1"}}, QueryStrategy: "UseIPv4"}, "", &report)
	if err != nil || report == nil {
		t.Fatal("render scoped policy")
	}
	missing := ""
	if mode == "base-missing" {
		missing = base
	}
	if mode == "special-missing" {
		missing = special
	}
	if (missing == "" && len(report.NotDrawn) != 0) || (missing != "" && (len(report.NotDrawn) != 1 || report.NotDrawn[0].Exit != missing)) {
		t.Fatal("wrong unavailable route report")
	}
	// Force the same destination for all names, including a reachable
	// direct fallback. Only the policy and the outbound select the source.
	var doc map[string]any
	if json.Unmarshal(blob, &doc) != nil {
		t.Fatal("decode rendered config")
	}
	doc["dns"].(map[string]any)["hosts"] = map[string]string{"gstatic.test": "127.0.0.1", "notgoogle.test": "127.0.0.1", google: "127.0.0.1", ordinary: "127.0.0.1", other: "127.0.0.1", direct: "127.0.0.1"}
	blob, err = json.Marshal(doc)
	path := filepath.Join(t.TempDir(), "routes.json")
	if err != nil || os.WriteFile(path, blob, 0600) != nil {
		t.Fatal("write private fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Getenv("XRAY_BIN"), "run", "-c", path)
	if cmd.Start() != nil {
		t.Fatal("start isolated core")
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	addr := "127.0.0.1:" + strconv.Itoa(port)
	if !waitListening(addr, 4*time.Second) {
		t.Fatal("core did not start")
	}

	var mu sync.Mutex
	seen := map[string][]string{}
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		mu.Lock()
		seen[r.URL.Path] = append(seen[r.URL.Path], ip+" "+r.Host)
		mu.Unlock()
		if r.Header.Get("X-Parallel") == "yes" {
			select {
			case arrived <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, r.URL.Path)
	}))
	defer func() { cancel(); srv.Close() }()
	_, targetPort, _ := net.SplitHostPort(srv.Listener.Addr().String())

	type probe struct {
		user     xrayClient
		name, ip string
	}
	run := func(probes ...probe) {
		parallel := len(probes) == 2
		type observation struct {
			name, source string
			pass         bool
		}
		results := make(chan observation, len(probes))
		for _, p := range probes {
			var token [16]byte
			if _, err := rand.Read(token[:]); err != nil {
				t.Fatal("nonce")
			}
			marker := "/" + hex.EncodeToString(token[:])
			go func() {
				proxy := &url.URL{Scheme: "socks5", User: url.UserPassword(p.user.Login, p.user.ID), Host: addr}
				tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
				defer tr.CloseIdleConnections()
				client := &http.Client{Transport: tr, Timeout: 4 * time.Second}
				host := p.name + ":" + targetPort
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+marker, nil)
				if parallel {
					req.Header.Set("X-Parallel", "yes")
				}
				resp, err := client.Do(req)
				ok := false
				if err == nil {
					body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64))
					_ = resp.Body.Close()
					ok = resp.StatusCode == 200 && readErr == nil && string(body) == marker
				}
				mu.Lock()
				hits := seen[marker]
				pass := err != nil && len(hits) == 0
				if p.ip != "" {
					pass = ok && len(hits) == 1 && hits[0] == p.ip+" "+host
				}
				source := "none"
				if len(hits) > 0 {
					source, _, _ = strings.Cut(hits[0], " ")
				}
				mu.Unlock()
				results <- observation{p.name, source, pass}
			}()
		}
		if parallel {
			for range 2 {
				select {
				case <-arrived:
				case <-time.After(3 * time.Second):
					t.Fatalf("no request overlap in %s", mode)
				}
			}
			close(release)
		}
		for range probes {
			if got := <-results; !got.pass {
				t.Fatalf("source or denial mismatch in %s for %s observed %s", mode, got.name, got.source)
			}
		}
	}
	g := probe{alice, google, "127.0.0.3"}
	c := probe{alice, ordinary, "127.0.0.2"}
	if missing == special {
		g.ip = ""
	}
	if missing == base {
		c.ip = ""
	}
	if missing == "" {
		run(g, c)
	} else {
		run(c)
		run(g)
	}
	run(probe{alice, other, g.ip})
	run(probe{alice, "gstatic.test", g.ip})
	run(probe{alice, "notgoogle.test", c.ip})
	run(probe{bob, google, c.ip})
	run(probe{bob, direct, "127.0.0.1"})
	if !waitListening(addr, time.Second) || ctx.Err() != nil {
		t.Fatal("control core lost")
	}
}
