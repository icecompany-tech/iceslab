//go:build linux

package contract

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Transport target lookup and PKI are synthetic. The exported push,
// router snapshots and VLESS identities come from TestE4NoAdsSquadPostgres.
func TestNoAdsProfileTransport(t *testing.T) {
	if os.Getenv("ICESLAB_NO_ADS_PAIR") != "1" {
		t.Skip("requires isolated pair runner")
	}
	ns, e := os.Readlink("/proc/self/ns/net")
	ifaces, err := net.Interfaces()
	home := os.Getenv("HOME")
	dir := filepath.Join(home, "pair")
	fi, stat := os.Lstat(dir)
	parent := os.Getenv("ICESLAB_NO_ADS_PARENT")
	if e != nil || parent == "" || ns == parent || err != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" || stat != nil || !fi.IsDir() || fi.Mode().Perm() != 0700 || !filepath.IsAbs(home) {
		t.Fatal("invalid isolated transport")
	}
	var input struct {
		A, B, KeyA, KeyB                string
		Issued                          map[string]string
		Handover, Restricted, Withdrawn wire.EntryDrawing
		Push                            wire.ApplyInboundsRequest
	}
	path := filepath.Join(home, "drawings")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 65536 {
		t.Fatal("invalid synthetic snapshot")
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &input) != nil || len(input.Issued) != 5 || len(input.Push.Inbounds) != 1 || input.Push.Chain == nil || input.Push.Chain.UserCore == nil || input.Push.Chain.SocksPassword == "" {
		t.Fatal("missing panel push")
	}
	p := newTransportTestPKI(t)
	write := func(name, text string) {
		t.Helper()
		h, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal("bridge file")
		}
		_, err = io.WriteString(h, text)
		if h.Close() != nil || err != nil {
			t.Fatal("bridge write")
		}
	}
	write("ca.crt", p.ca.certPEM)
	write("client.crt", p.panel.certPEM)
	write("server.key", p.agent.keyPEM)
	write("server.crt", p.agent.certPEM)
	write("setup", "")
	deadline := time.Now().Add(12 * time.Second)
	for {
		if fi, err := os.Lstat(filepath.Join(dir, "ready")); err == nil && fi.Mode() == 0600 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("agent not ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	port, err := os.ReadFile(filepath.Join(dir, "port"))
	n, e := strconv.Atoi(string(port))
	if err != nil || e != nil || n < 1024 || n > 65535 {
		t.Fatal("invalid loopback port")
	}
	tr, db := p.transport(t, net.JoinHostPort("localhost", string(port)))
	ctx, cancel := context.WithTimeout(t.Context(), 37*time.Second)
	defer cancel()
	// Use a nonprivileged port and a controlled resolver. Keep the
	// panel's entry base, policy and Chain intact.
	in := &input.Push.Inbounds[0]
	if in.Port != 443 || in.Protocol != "xray" || in.ID == "" {
		t.Fatal("unexpected panel binding")
	}
	in.Port = 12443
	resolver, sawDNS := profileDNS(t)
	input.Push.Dns = resolver
	ack, err := tr.ApplyInbounds(ctx, db.id, input.Push)
	if err != nil || ack.Applied != 1 || ack.Skipped != 0 {
		t.Fatal("full handover not acknowledged")
	}
	state := func() string {
		t.Helper()
		stamp, err := tr.EntryState(ctx, db.id)
		if err != nil {
			t.Fatal("entry state unavailable")
		}
		return stamp
	}
	add := func(id, key, name string) wire.AddUserRequest {
		return wire.AddUserRequest{UserID: id, Username: name, Credentials: wire.ProtocolCredentials{XrayUUID: key}, InboundIDs: &[]string{in.ID}}
	}
	a, b := add(input.A, input.KeyA, "first"), add(input.B, input.KeyB, "neighbor")
	send := func(user wire.AddUserRequest, rev int64, d wire.EntryDrawing, stale bool, epoch string) {
		t.Helper()
		hash, err := wire.EntryDrawingDigest(d)
		if err != nil {
			t.Fatal("snapshot digest")
		}
		current := state()
		if epoch == "" {
			err = tr.AddEntryUser(ctx, db.id, user, rev, current, d, hash)
		} else {
			err = tr.RestoreEntryUser(ctx, db.id, user, rev, current, d, hash, epoch)
		}
		if stale {
			if !errors.Is(err, ErrAgentEntryStateConflict) || state() != current {
				t.Fatal("stale revision changed entry")
			}
			return
		}
		if err != nil || state() == current {
			t.Fatalf("entry acknowledgement failed at revision %d conflict %t unavailable %t", rev, errors.Is(err, ErrAgentEntryStateConflict), errors.Is(err, ErrAgentUnconfirmed))
		}
	}
	// The production full push leaves p0/d1 open to both roster members.
	// Capture its first narrowing before any versioned entry command.
	requireOpenPlainRoute(t, input.Push.Chain.UserCore.Fragments, input.Restricted, input.A, input.B)
	if err := tr.AddInboundRoster(ctx, db.id, []wire.AddUserRequest{a, b}, nil); err != nil {
		t.Fatal("initial ordinary roster declined")
	}
	udp := newProfileDatagrams(t, input.Issued, sawDNS, false)
	probe, hold := profileProbes(t, ctx, input.Issued, input.Push.Chain.SocksPassword, sawDNS, udp)
	checkFirstPlainClosure(t, udp, probe, hold, func() { send(a, 1, input.Restricted, false, "") }, func() { send(a, 1, input.Handover, true, "") }, func() { send(a, 2, input.Handover, false, "") })
	send(b, 3, input.Handover, false, "")
	check := func(first, second string) {
		t.Helper()
		probe("A1701", "google.test", first)
		probe("A1702", "google.test", second)
		probe("B0001", "google.test", "1-p0")
		probe("A0002", "google.test", "2-p0")
		probe("A1701", "blocked.google.test", "")
		probe("A1702", "blocked.google.test", "")
		probe("B0001", "blocked.google.test", "direct")
	}
	check("2-p23", "2-p23")
	probe("A1702", "control.test", "1-p23")
	send(a, 4, input.Restricted, false, "")
	check("", "2-p23")
	probe("A0001", "google.test", "")
	send(a, 1, input.Handover, true, "")
	check("", "2-p23")
	send(a, 5, input.Withdrawn, false, "")
	check("", "")
	probe("A0001", "google.test", "2-p0")
	epoch, owned, err := tr.EntryRosterEpoch(ctx, db.id)
	if err != nil || !owned {
		t.Fatal("entry ownership")
	}
	// Even a new leaf signed by the same CA is not the pinned operator.
	prior := state()
	other := p
	other.panel = transportCert(t, &p.ca, x509.ExtKeyUsageClientAuth)
	foreign, target := other.transport(t, net.JoinHostPort("localhost", string(port)))
	if _, err := foreign.ApplyInbounds(ctx, target.id, input.Push); !errors.Is(err, ErrAgentUnconfirmed) || state() != prior {
		t.Fatal("untrusted operator reached the agent")
	}
	// Neither a stale recovery job nor an unprovable mixed AWG request
	// may reinstall the original policy or change the durable entry state.
	badEpoch := epoch[1:] + "0"
	if badEpoch == epoch {
		badEpoch = epoch[1:] + "1"
	}
	send(a, 6, input.Handover, true, badEpoch)
	mixed := a
	mixed.Credentials.AmneziaWGAllowedIP = "10.77.0.2/32"
	h, err := wire.EntryDrawingDigest(input.Handover)
	if err != nil || !errors.Is(tr.RestoreEntryUser(ctx, db.id, mixed, 6, prior, input.Handover, h, epoch), ErrAgentAWGCheckUnavailable) || state() != prior {
		t.Fatal("mixed restore without AWG proof")
	}
	check("", "")
	send(a, 6, input.Withdrawn, false, epoch)
	check("", "")
	write("done", "")
}

// A distinct HTTP listener identifies each (direction, SOCKS account).
// Exact nonces and receiver counts distinguish an exit from a proxy error.
func profileProbes(t *testing.T, ctx context.Context, ids map[string]string, password string, sawDNS func(string) bool, datagrams *profileDatagrams) (func(string, string, string), func(string, string) *heldProfile) {
	t.Helper()
	type obj = map[string]any
	var in, out, rules []obj
	var mu sync.Mutex
	seen := map[string][]string{}
	denied := map[string]string{}
	listener := func(marker string, on443 bool) string {
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Receiver-ID", r.Context().Value(heldProfileKey{}).(string))
			w.Header().Set("X-Receiver-Peer", r.RemoteAddr)
			w.Header().Set("X-Receiver-Host", r.Host)
			mu.Lock()
			seen[r.URL.Path] = append(seen[r.URL.Path], marker)
			mu.Unlock()
			_, _ = io.WriteString(w, marker+r.URL.Path)
		}))
		s.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, heldProfileKey{}, uuid.NewString())
		}
		if on443 {
			if s.Listener.Close() != nil {
				t.Fatal("close temporary TCP witness")
			}
			l, err := net.Listen("tcp4", "127.0.0.1:443")
			if err != nil {
				t.Fatal("TCP 443 witness unavailable")
			}
			s.Listener = l
		}
		s.Start()
		t.Cleanup(s.Close)

		return s.Listener.Addr().String()
	}
	_, directPort, err := net.SplitHostPort(listener("direct", false))
	if err != nil {
		t.Fatal("direct listener")
	}
	clients := map[string]*http.Client{}
	out = append(out, obj{"tag": "deny", "protocol": "blackhole"})
	if datagrams != nil {
		if datagrams.quic {
			listener("direct", true)
		}
		in, out, rules = datagrams.routes(in, out, rules)
	}
	listenerEndpoints := make([]string, 0, 7)
	for _, direction := range []string{"1", "2"} {
		socksPort := "2600" + direction
		listenerEndpoints = append(listenerEndpoints, net.JoinHostPort("127.0.0.1", socksPort))
		in = append(in, obj{"tag": direction, "protocol": "socks", "listen": "127.0.0.1", "port": socksPort, "settings": obj{"auth": "password", "udp": datagrams != nil, "accounts": []obj{{"user": "p0", "pass": password}, {"user": "p23", "pass": password}}}})
		for _, account := range []string{"p0", "p23"} {
			marker := direction + "-" + account
			out = append(out, obj{"tag": marker, "protocol": "freedom", "settings": obj{"redirect": listener(marker, false)}})
			rules = append(rules, obj{"type": "field", "inboundTag": []string{direction}, "user": []string{account}, "outboundTag": marker})
		}
	}
	for i, tag := range []string{"A0001", "A0002", "A1701", "A1702", "B0001"} {
		if _, err := uuid.Parse(ids[tag]); err != nil {
			t.Fatal("invalid issued UUID")
		}
		port := 12500 + i
		in = append(in, obj{"tag": tag, "protocol": "http", "listen": "127.0.0.1", "port": port, "settings": obj{}})
		out = append(out, obj{"tag": "out-" + tag, "protocol": "vless", "settings": obj{"vnext": []obj{{"address": "127.0.0.1", "port": 12443, "users": []obj{{"id": ids[tag], "encryption": "none"}}}}}})
		rules = append(rules, obj{"type": "field", "inboundTag": []string{tag}, "outboundTag": "out-" + tag})
		proxy := url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)}
		clients[tag] = &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(&proxy), DisableKeepAlives: true}}
		listenerEndpoints = append(listenerEndpoints, proxy.Host)
	}
	path := filepath.Join(t.TempDir(), "clients.json")
	config, err := json.Marshal(obj{"inbounds": in, "outbounds": out, "routing": obj{"rules": rules}})
	if err != nil || os.WriteFile(path, config, 0600) != nil {
		t.Fatal("client config")
	}
	cmd := exec.CommandContext(ctx, os.Getenv("XRAY_BIN"), "run", "-c", path)
	if cmd.Start() != nil {
		t.Fatal("client process")
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		mu.Lock()
		defer mu.Unlock()
		for key, host := range denied {
			if len(seen[key]) != 0 || host != "" && sawDNS(host) {
				t.Error("late delivery on denied route")
			}
		}
	})
	ready := func(tag string) {
		t.Helper()
		target := clients[tag].Transport.(*http.Transport)
		proxy, _ := target.Proxy(nil)
		c, err := net.DialTimeout("tcp4", proxy.Host, 150*time.Millisecond)
		if err != nil {
			t.Fatal("profile client down")
		}
		_ = c.Close()
	}
	if err := waitProfileTCPListeners(listenerEndpoints, time.Now().Add(4*time.Second)); err != nil {
		t.Fatal("profile clients not ready")
	}
	return func(tag, domain, want string) {
			t.Helper()
			ready(tag)
			key := "/" + uuid.NewString()
			host := key[1:] + "." + domain
			req, err := http.NewRequestWithContext(ctx, "GET", "http://"+net.JoinHostPort(host, directPort)+key, nil)
			if err != nil {
				t.Fatal("probe request")
			}
			resp, err := clients[tag].Do(req)
			var body []byte
			status := 0
			if resp != nil {
				status = resp.StatusCode
				body, _ = io.ReadAll(io.LimitReader(resp.Body, 128))
				_ = resp.Body.Close()
			}
			mu.Lock()
			defer mu.Unlock()
			hits := seen[key]
			if sawDNS(host) != (want == "direct") {
				t.Fatalf("unexpected DNS path %s HTTP %d", tag, status)
			}
			if want == "deny-offline" || want == "deny-offline-again" {
				// Report a stale grant only on a positively identified fresh route.
				// Continue through reconnect so that the eventual ACK is checked too.
				if err == nil && status == 200 && string(body) == "2-p23"+key && len(hits) == 1 && hits[0] == "2-p23" {
					t.Errorf("stale p23 admitted through second direction during %s", want)
					return
				}
				want = ""
			}
			if want == "" {
				if ctx.Err() != nil || len(hits) != 0 || err == nil && status != 502 && status != 503 {
					t.Fatalf("unexpected profile admission %s HTTP %d", tag, status)
				}
				denied[key] = host
			} else if err != nil || status != 200 || string(body) != want+key || len(hits) != 1 || hits[0] != want {
				t.Fatalf("wrong profile %s HTTP %d hits %d", tag, status, len(hits))
			}
		}, func(tag, want string) *heldProfile {
			proxy, _ := clients[tag].Transport.(*http.Transport).Proxy(nil)
			port := directPort
			if want == "tcp443" && datagrams != nil {
				port, want = "443", "direct"
			}
			stream := holdProfile(t, proxy.Host, port, want)
			stream.forbid = func(key string) { mu.Lock(); defer mu.Unlock(); denied[key] = "" }
			return stream
		}
}

func waitProfileTCPListeners(endpoints []string, deadline time.Time) error {
	for _, endpoint := range endpoints {
		for {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return fmt.Errorf("listener readiness deadline")
			}
			conn, err := net.DialTimeout("tcp4", endpoint, min(100*time.Millisecond, remaining))
			if err == nil {
				if closeErr := conn.Close(); closeErr != nil {
					return fmt.Errorf("listener readiness close")
				}
				break
			}
			remaining = time.Until(deadline)
			if remaining <= 0 {
				return fmt.Errorf("listener readiness deadline")
			}
			time.Sleep(min(25*time.Millisecond, remaining))
		}
	}
	return nil
}

func TestWaitProfileTCPListeners(t *testing.T) {
	early, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("early listener")
	}
	defer func() { _ = early.Close() }()
	last, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("last listener")
	}
	defer func() { _ = last.Close() }()
	endpoints := []string{early.Addr().String(), last.Addr().String()}
	if err := waitProfileTCPListeners(endpoints, time.Now().Add(time.Second)); err != nil {
		t.Fatal("listeners should become ready")
	}
	if err := early.Close(); err != nil {
		t.Fatal("close early listener")
	}
	if err := waitProfileTCPListeners(endpoints, time.Now().Add(100*time.Millisecond)); err == nil {
		t.Fatal("missing early listener was accepted")
	}
	conn, err := net.DialTimeout("tcp4", last.Addr().String(), 100*time.Millisecond)
	if err != nil {
		t.Fatal("last listener should remain ready")
	}
	if err := conn.Close(); err != nil {
		t.Fatal("close last readiness connection")
	}
}
