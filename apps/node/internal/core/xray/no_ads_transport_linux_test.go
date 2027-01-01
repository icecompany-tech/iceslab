//go:build linux

package xray

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// One TCP DNS server per core. Each returns a different address for the same
// name. Record queries independently of HTTP, including leaks on a failed leg.
type routeDNS struct {
	cfg   *dto.DnsCfg
	mu    sync.Mutex
	names map[string]bool
}

func (d *routeDNS) saw(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.names[name]
}

func newRouteDNS(t *testing.T, last byte) *routeDNS {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &routeDNS{names: map[string]bool{}, cfg: &dto.DnsCfg{
		Servers: []dto.DnsServer{{Address: "tcp+local://" + l.Addr().String()}}, QueryStrategy: "UseIPv4", DisableCache: true,
	}}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(4 * time.Second))
				var size [2]byte
				if _, err := io.ReadFull(c, size[:]); err != nil {
					return
				}
				q := make([]byte, int(binary.BigEndian.Uint16(size[:])))
				if len(q) < 17 || len(q) > 4096 {
					return
				}
				if _, err := io.ReadFull(c, q); err != nil || binary.BigEndian.Uint16(q[4:6]) != 1 {
					return
				}
				var labels []string
				i := 12
				for i < len(q) && q[i] != 0 {
					n := int(q[i])
					if n > 63 || i+1+n >= len(q) {
						return
					}
					labels = append(labels, string(q[i+1:i+1+n]))
					i += n + 1
				}
				if i+5 > len(q) || binary.BigEndian.Uint16(q[i+1:i+3]) != 1 || binary.BigEndian.Uint16(q[i+3:i+5]) != 1 {
					return
				} // A, IN
				name := strings.ToLower(strings.Join(labels, "."))
				d.mu.Lock()
				d.names[name] = true
				d.mu.Unlock()
				answer := append([]byte{0, 0, q[0], q[1], 0x81, 0x80, 0, 1, 0, 1, 0, 0, 0, 0}, q[12:i+5]...)
				answer = append(answer, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4, 127, 0, 0, last)
				binary.BigEndian.PutUint16(answer, uint16(len(answer)-2))
				_, _ = c.Write(answer)
			}()
		}
	}()
	t.Cleanup(func() { _ = l.Close(); wg.Wait() })
	return d
}

// Unlike the missing-fragment case the entry keeps its original config and
// process throughout. Each exit is a separate Xray with a raw VLESS link.
func TestNoAdsLiveExitLoss(t *testing.T) {
	runNoAdsLive(t, nil)
}

func noAdsOverlapStage(stage string) string {
	switch stage {
	case "parallel", "parallel-variant", "parallel-account":
		return stage
	default:
		return "other"
	}
}

func noAdsOverlapCause(status int, requestErr, readErr error, echoed bool) string {
	if status != 0 && status != http.StatusOK {
		return "status"
	}
	err := requestErr
	if err == nil {
		err = readErr
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "deadline"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "reset"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	}
	// An outer network error can report Timeout false when another wrapper
	// separates it from the timeout. Check each error in the chain.
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		if netErr, ok := cause.(net.Error); ok && netErr.Timeout() {
			return "deadline"
		}
	}
	switch {
	case requestErr != nil:
		return "transport"
	case readErr != nil || !echoed:
		return "body"
	default:
		return "early"
	}
}

func TestNoAdsOverlapStage(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{input: "parallel", want: "parallel"},
		{input: "parallel-variant", want: "parallel-variant"},
		{input: "parallel-account", want: "parallel-account"},
		{input: "parallel\nT28_OVERLAP", want: "other"},
	} {
		if got := noAdsOverlapStage(tc.input); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestNoAdsOverlapCause(t *testing.T) {
	wrap := func(err error) error {
		return &url.Error{Op: "Get", URL: "synthetic", Err: &net.OpError{Op: "read", Err: fmt.Errorf("wrapped: %w", err)}}
	}
	for _, tc := range []struct {
		name    string
		err     error
		readErr error
		status  int
		echoed  bool
		want    string
	}{
		{name: "refused", err: wrap(syscall.ECONNREFUSED), want: "refused"},
		{name: "reset", err: wrap(syscall.ECONNRESET), want: "reset"},
		{name: "cancelled", err: wrap(context.Canceled), want: "cancelled"},
		{name: "deadline", err: wrap(context.DeadlineExceeded), want: "deadline"},
		{name: "socket deadline", err: wrap(os.ErrDeadlineExceeded), want: "deadline"},
		{name: "network timeout", err: wrap(&net.DNSError{IsTimeout: true}), want: "deadline"},
		{name: "eof", err: wrap(io.EOF), want: "eof"},
		{name: "unexpected eof", err: wrap(io.ErrUnexpectedEOF), want: "eof"},
		{name: "other transport", err: wrap(errors.New("synthetic transport failure")), want: "transport"},
		{name: "HTTP refusal", status: http.StatusForbidden, readErr: wrap(io.ErrUnexpectedEOF), want: "status"},
		{name: "body deadline", status: http.StatusOK, readErr: wrap(context.DeadlineExceeded), want: "deadline"},
		{name: "body truncated", status: http.StatusOK, readErr: wrap(io.ErrUnexpectedEOF), want: "eof"},
		{name: "other body error", status: http.StatusOK, readErr: wrap(errors.New("synthetic body failure")), want: "body"},
		{name: "invalid echo", status: http.StatusOK, want: "body"},
		{name: "valid early echo", status: http.StatusOK, echoed: true, want: "early"},
	} {
		if got := noAdsOverlapCause(tc.status, tc.err, tc.readErr, tc.echoed); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func runNoAdsLive(t *testing.T, squad *noAdsSquad) {
	requireNoAdsIsolation(t)
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	t.Cleanup(cancel)
	type obj = map[string]any
	type leg struct {
		port                  int
		id, tag, source, dest string
		dns                   *routeDNS
		cmd                   *exec.Cmd
	}
	handover := squad != nil && squad.Before.Mode == "handover"
	used := map[int]bool{26001: true, 26002: true}
	port := func() int {
		for {
			p := freePort(t)
			if !used[p] {
				used[p] = true
				return p
			}
		}
	}
	base := &leg{port: port(), id: uuid.NewString(), tag: "cascade-link-out-chain-d1", source: "127.0.0.2", dest: "127.0.0.22", dns: newRouteDNS(t, 22)}
	special := &leg{port: port(), id: uuid.NewString(), tag: "cascade-link-out-chain-d2", source: "127.0.0.3", dest: "127.0.0.33", dns: newRouteDNS(t, 33)}
	entry := &leg{port: port(), source: "127.0.0.1", dest: "127.0.0.11", dns: newRouteDNS(t, 11)}
	addr := func(l *leg) string { return "127.0.0.1:" + strconv.Itoa(l.port) }
	raw := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal("marshal leg")
		}
		return b
	}
	stream := obj{"network": "raw", "security": "none"}
	start := func(l *leg, config []byte) {
		path := filepath.Join(t.TempDir(), "core.json")
		if os.WriteFile(path, config, 0600) != nil {
			t.Fatal("write private core config")
		}
		cmd := exec.CommandContext(ctx, os.Getenv("XRAY_BIN"), "run", "-c", path)
		if cmd.Start() != nil {
			t.Fatal("start core")
		}
		l.cmd = cmd
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		if !waitListening(addr(l), 3*time.Second) {
			t.Fatalf("core not listening for %s", l.tag)
		}
	}
	hops := &CascadeFragments{}
	var password string
	var profiles = map[*leg]*leg{}
	if handover {
		hops.Outbounds, password = handoverAccounts(t, squad.Socks)
		base.port, special.port = 26001, 26002
		profiles[base] = &leg{source: "127.0.0.23", dest: base.dest, dns: base.dns}
		profiles[special] = &leg{source: "127.0.0.34", dest: special.dest, dns: special.dns}
	}
	launchExit := func(l *leg) {
		if handover {
			// The credentials come from the panel's SOCKS outbounds. Only the
			// downstream engine is a witness, with a distinct source per account.
			start(l, raw(obj{
				"dns":       renderDnsSection(l.dns.cfg),
				"inbounds":  []obj{{"listen": "127.0.0.1", "port": l.port, "protocol": "socks", "settings": obj{"auth": "password", "accounts": []obj{{"user": "p0", "pass": password}, {"user": "p23", "pass": password}}}}},
				"outbounds": []obj{{"tag": "deny", "protocol": "blackhole"}, {"tag": "plain", "protocol": "freedom", "sendThrough": l.source, "settings": obj{"domainStrategy": "UseIPv4"}}, {"tag": "variant", "protocol": "freedom", "sendThrough": profiles[l].source, "settings": obj{"domainStrategy": "UseIPv4"}}},
				"routing":   obj{"rules": []obj{{"type": "field", "user": []string{"p23"}, "outboundTag": "variant"}, {"type": "field", "user": []string{"p0"}, "outboundTag": "plain"}}},
			}))
			return
		}
		fragment := &CascadeFragments{
			Inbounds: []json.RawMessage{raw(obj{"listen": "127.0.0.1", "port": l.port, "protocol": "vless", "tag": "cascade-link-in", "streamSettings": stream,
				"settings": obj{"clients": []obj{{"id": l.id}}, "decryption": "none"}})},
			RoutingRules: []json.RawMessage{raw(obj{"type": "field", "inboundTag": []string{"cascade-link-in"}, "outboundTag": "direct"})},
		}
		blob, err := renderMultiConfig(nil, nil, fragment, port(), nil, l.dns.cfg)
		if err != nil {
			t.Fatal("render exit")
		}
		var doc obj
		if json.Unmarshal(blob, &doc) != nil {
			t.Fatal("decode exit")
		}
		// Only the test source address is injected. Use the rendered DNS strategy.
		for _, v := range doc["outbounds"].([]any) {
			if ob := v.(obj); ob["tag"] == "direct" {
				ob["sendThrough"] = l.source
			}
		}
		start(l, raw(doc))
	}
	if squad != nil && !handover {
		base.tag, special.tag = "cascade-link-out-d1-0", "cascade-link-out-d2-0"
	}
	for _, l := range []*leg{base, special} {
		launchExit(l)
		if handover {
			continue
		}
		hops.Outbounds = append(hops.Outbounds, raw(obj{"tag": l.tag, "protocol": "vless", "streamSettings": stream,
			"mux":      obj{"enabled": true, "concurrency": 8},
			"settings": obj{"vnext": []obj{{"address": "127.0.0.1", "port": l.port, "users": []obj{{"id": l.id, "encryption": "none"}}}}}}))
	}
	scoped, other := alice, bob
	// Entry gates refer to panel user IDs. VLESS credentials are independent.
	scoped.Email, other.Email = scoped.ID, other.ID
	scoped.ID, other.ID = uuid.NewString(), uuid.NewString()
	initialPolicy := json.RawMessage(os.Getenv("ICESLAB_NO_ADS_POLICY"))
	if squad != nil {
		// Use the identities issued by the actual fixture. Only the transport
		// endpoint is replaced with a private loopback VLESS hop.
		scoped.Email, other.Email = squad.A, squad.B
		scoped.ID, other.ID = squad.KeyA, squad.KeyB
		initialPolicy = squad.Before.Policy
	} else {
		var wire dto.NodePolicy
		if json.Unmarshal([]byte(os.Getenv("ICESLAB_NO_ADS_POLICY")), &wire) != nil || len(wire.Rules) != 4 {
			t.Fatal("missing panel policy")
		}
		policy := wire.Rules
		if policy[0].Action.Kind != dto.PolicyActionBlockUsers || policy[1].Action.Exit != special.tag || policy[2].Action.Exit != base.tag {
			t.Fatal("wrong scoped policy order")
		}
	}
	doors := func(allowed []string) []json.RawMessage {
		return []json.RawMessage{
			raw(obj{"type": "field", "vlessRoute": "1", "user": allowed, "outboundTag": base.tag}),
			raw(obj{"type": "field", "vlessRoute": "2", "user": []string{scoped.Email}, "outboundTag": special.tag}),
			raw(obj{"type": "field", "vlessRoute": "1,2", "outboundTag": "blocked"}),
		}
	}
	hops.RoutingRules = doors([]string{scoped.Email, other.Email})
	if squad != nil {
		hops.RoutingRules = squad.Before.RoutingRules
	}
	adapter := New(Config{
		ConfigPath: filepath.Join(t.TempDir(), "entry.json"), BinaryPath: os.Getenv("XRAY_BIN"),
		Inbound: InboundConfig{ListenHost: "127.0.0.1", ApiPort: port()},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() {
		if err := adapter.Stop(context.Background()); err != nil {
			t.Error("entry cleanup")
		}
	})
	binding := uuid.NewString()
	for _, u := range []xrayClient{scoped, other} {
		if adapter.AddUserOn(core.User{UserID: u.Email, Username: u.Login, XrayUUID: u.ID}, []string{binding}) != nil {
			t.Fatal("cache bound VLESS user")
		}
	}
	if adapter.ApplyPolicy(initialPolicy) != nil || adapter.ApplyDns(raw(entry.dns.cfg)) != nil || adapter.ApplyCascade(raw(hops)) != nil {
		t.Fatal("entry policy preparation")
	}
	if adapter.ApplyIdentifiedInbound(binding, entry.port, raw(obj{"subprotocol": "vless", "network": "raw", "security": "none"})) != nil || !waitListening(addr(entry), 4*time.Second) {
		t.Fatal("adapter entry unavailable")
	}
	entryPID := func() int {
		adapter.mu.Lock()
		defer adapter.mu.Unlock()
		if adapter.proc == nil || !adapter.proc.Running() || adapter.proc.PID() <= 0 {
			t.Fatal("no running entry")
		}
		return adapter.proc.PID()
	}
	pid := entryPID()
	// Distinct non-default loopback sources are visible in Xray's online map.
	clientIPs := map[string]string{scoped.Email: "127.0.0.71", other.Email: "127.0.0.72"}
	profile := func(u xrayClient, route string) xrayClient {
		u.ID = u.ID[:14] + route + u.ID[18:]
		return u
	}
	scoped, other = profile(scoped, "0001"), profile(other, "0001")
	retained := profile(scoped, "0002")
	proxies := map[string]string{}
	var variant, secondVariant, forged, secondForged xrayClient
	clients := []xrayClient{scoped, other, retained}
	if squad != nil {
		scoped.ID, other.ID, retained.ID = squad.Issued["A0001"], squad.Issued["B0001"], squad.Issued["A0002"]
		variant, secondVariant, forged, secondForged = scoped, scoped, profile(other, "1701"), profile(other, "1702")
		variant.ID, secondVariant.ID = squad.Issued["A1701"], squad.Issued["A1702"]
		clients = []xrayClient{scoped, other, retained, variant, secondVariant, forged, secondForged}
	}
	for _, u := range clients {
		client := &leg{port: port(), tag: "client"}
		start(client, raw(obj{
			"inbounds": []obj{{"listen": "127.0.0.1", "port": client.port, "protocol": "socks",
				"settings": obj{"auth": "password", "accounts": []obj{{"user": u.Login, "pass": u.ID}}}}},
			"outbounds": []obj{{"protocol": "vless", "sendThrough": clientIPs[u.Email], "streamSettings": stream,
				"settings": obj{"vnext": []obj{{"address": "127.0.0.1", "port": entry.port, "users": []obj{{"id": u.ID, "encryption": "none"}}}}}}},
		}))
		proxies[u.ID] = addr(client)
	}

	// All four destination addresses, including the client's original IP
	// and Direct, are reachable. No denial can be explained by a closed sink.
	sink, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	target := strconv.Itoa(sink.Addr().(*net.TCPAddr).Port)
	var mu sync.Mutex
	seen := map[string][]string{}
	arrived := make(chan string, 2)
	release := make(chan struct{})
	srv := &http.Server{ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 50 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, _, _ := net.SplitHostPort(r.RemoteAddr)
		to := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr).IP.String()
		mu.Lock()
		seen[r.URL.Path] = append(seen[r.URL.Path], from+" "+to+" "+r.Host)
		mu.Unlock()
		if r.Header.Get("X-Held") == "yes" {
			w.Header().Set("X-Observed-Peer", r.RemoteAddr)
			w.Header().Set("X-Observed-Destination", to)
			w.Header().Set("X-Observed-Host", r.Host)
		}
		if r.Header.Get("X-Overlap") == "1" {
			select {
			case arrived <- r.URL.Path:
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
	})}
	go func() { _ = srv.Serve(sink) }()
	t.Cleanup(func() { cancel(); _ = srv.Close() })
	type probe struct {
		user   xrayClient
		suffix string
		want   *leg
		byIP   bool
	}
	var denied []string
	expected := map[string]*leg{}
	run := func(stage string, checks ...probe) {
		type result struct {
			name, marker, host string
			p                  probe
			index, status      int
			echoed             bool
			err, readErr       error
		}
		results := make(chan result, len(checks))
		markers := make([]string, len(checks))
		for i, p := range checks {
			token := uuid.NewString()
			marker := "/" + token
			markers[i] = marker
			go func() {
				name := token + "." + p.suffix
				if net.ParseIP(p.suffix) != nil {
					name = p.suffix
				}
				host := name + ":" + target
				dial := host
				if p.byIP {
					dial = "127.0.0.44:" + target
				}
				proxy := &url.URL{Scheme: "socks5", User: url.UserPassword(p.user.Login, p.user.ID), Host: proxies[p.user.ID]}
				tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
				defer tr.CloseIdleConnections()
				c := &http.Client{Transport: tr, Timeout: 5 * time.Second}
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+dial+marker, nil)
				req.Host = host
				if len(checks) == 2 {
					req.Header.Set("X-Overlap", "1")
				}
				res, err := c.Do(req)
				status, echoed := 0, false
				var readErr error
				if res != nil {
					status = res.StatusCode
				}
				if err == nil {
					var body []byte
					body, readErr = io.ReadAll(io.LimitReader(res.Body, 64))
					_ = res.Body.Close()
					echoed = readErr == nil && status == http.StatusOK && string(body) == marker
				}
				results <- result{name: name, marker: marker, host: host, p: p, index: i + 1,
					status: status, echoed: echoed, err: err, readErr: readErr}
			}()
		}
		if len(checks) == 2 {
			reportOverlap := func(index int, cause string) {
				// Sample actual origin arrivals, even if select took a result
				// or timeout before consuming their queued notifications.
				mu.Lock()
				arrivals := 0
				for _, marker := range markers {
					if len(seen[marker]) != 0 {
						arrivals++
					}
				}
				mu.Unlock()
				fmt.Printf("T28_OVERLAP stage=%s probe=%d cause=%s arrivals=%d expired=%t\n",
					noAdsOverlapStage(stage), index, cause, arrivals, ctx.Err() != nil)
			}
			unique := map[string]bool{}
			for range 2 {
				select {
				case path := <-arrived:
					unique[path] = true
				case r := <-results:
					reportOverlap(r.index, noAdsOverlapCause(r.status, r.err, r.readErr, r.echoed))
					t.Fatalf("%s request ended before overlap: failed=%t echoed=%t arrivals=%d", stage, r.err != nil, r.echoed, len(unique))
				case <-time.After(4 * time.Second):
					reportOverlap(0, "missing")
					t.Fatalf("%s overlap missing: arrivals=%d expired=%t", stage, len(unique), ctx.Err() != nil)
				}
			}
			close(release)
			if len(unique) != 2 {
				t.Fatal("duplicate parallel marker")
			}
		}
		for range checks {
			r := <-results
			expected[r.name] = r.p.want
			mu.Lock()
			hits := seen[r.marker]
			mu.Unlock()
			for _, l := range []*leg{entry, base, special} {
				if l.dns.saw(r.name) != (r.p.want != nil && net.ParseIP(r.name) == nil && l.dns == r.p.want.dns) {
					t.Fatalf("%s resolver mismatch for %s on %s", stage, r.p.suffix, l.source)
				}
			}
			if want := r.p.want; want != nil {
				if !r.echoed || len(hits) != 1 || hits[0] != want.source+" "+want.dest+" "+r.host {
					t.Fatalf("%s wrong exit or answer for %s count %d", stage, r.p.suffix, len(hits))
				}
			} else {
				if r.err == nil || len(hits) != 0 || ctx.Err() != nil {
					t.Fatalf("%s traffic escaped", stage)
				}
				denied = append(denied, r.marker)
			}
		}
	}
	verify := func(count int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(denied) != count || ctx.Err() != nil {
			t.Fatal("incomplete loss cycle")
		}
		for name, want := range expected {
			for _, l := range []*leg{entry, base, special} {
				if l.dns.saw(name) != (want != nil && net.ParseIP(name) == nil && l.dns == want.dns) {
					t.Fatal("late DNS fallback")
				}
			}
		}
		for _, marker := range denied {
			if len(seen[marker]) != 0 {
				t.Fatal("late fallback")
			}
		}
	}
	g := probe{scoped, "google.test", special, true}
	normal := probe{scoped, "control.test", base, false}
	neighbor := probe{other, "google.test", base, true}
	direct := probe{other, "direct.invalid", entry, false}
	if handover {
		g.byIP, neighbor.byIP = false, false
		direct = probe{variant, "google.test", profiles[special], false}
		run("parallel-account", direct, g)
		run("alternate-base", probe{secondVariant, "control.test", profiles[base], false})
		run("same-special", probe{secondVariant, "google.test", profiles[special], false})
		run("same-base", probe{variant, "control.test", profiles[base], false})
		run("foreign-first", probe{forged, "google.test", nil, false})
		run("foreign-second", probe{secondForged, "google.test", nil, false})
		run("unchanged", neighbor)
		run("plain-direct", probe{scoped, "blocked.google.test", entry, false})
		run("plain-ip-guard", probe{scoped, "ip-guard.test", entry, false})
		run("known-denied", probe{variant, "127.0.0.11", nil, false})
		run("known-permitted", probe{variant, "127.0.0.12", &leg{source: entry.source, dest: "127.0.0.12"}, false})
		for _, u := range []xrayClient{variant, secondVariant} {
			run("profile-before-direct", probe{u, "blocked.google.test", nil, false})
			run("profile-before-address", probe{u, "ip-guard.test", nil, false})
		}
	} else if squad != nil {
		g.byIP, neighbor.byIP = false, false
		direct = probe{variant, "google.test", entry, false}
		run("parallel-variant", direct, g)
		run("variant-second", probe{secondVariant, "google.test", entry, true})
		for _, u := range []xrayClient{variant, secondVariant} {
			run("variant-block", probe{u, "blocked.google.test", nil, false})
		}
		run("foreign", probe{forged, "google.test", nil, false})
		run("foreign-second", probe{secondForged, "google.test", nil, false})
		run("unrelated", probe{variant, "notgoogle.test", base, false})
		run("ip-site", probe{variant, "ifconfig.me.test", base, false})
		for _, domain := range []string{"youtube.test", "gstatic.test"} {
			run("special-category", probe{variant, domain, special, false})
			run("ordinary-category", probe{other, domain, base, false})
		}
		run("neighbor", neighbor)
	} else {
		run("parallel", g, normal)
		run("scope-block", probe{scoped, "unavailable.test", nil, true})
		run("scope-neighbor", probe{other, "unavailable.test", base, true})
		run("neighbor", neighbor)
		run("direct", direct)
	}
	for _, lost := range []*leg{special, base} {
		if lost.cmd.Process.Kill() != nil || lost.cmd.Wait() == nil {
			t.Fatal("failed to stop selected exit")
		}
		// Count actual attempts on the stopped port, without accepting any payload.
		refuse, err := net.Listen("tcp4", addr(lost))
		if err != nil {
			t.Fatal("refusal witness bind")
		}
		var refused atomic.Int32
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				c, err := refuse.Accept()
				if err != nil {
					return
				}
				refused.Add(1)
				_ = c.Close()
			}
		}()
		t.Cleanup(func() { _ = refuse.Close(); <-done })
		for _, p := range []probe{g, normal, neighbor, direct} {
			if p.want == lost || handover && p.want == profiles[lost] {
				p.want = nil
			}
			before := refused.Load()
			run(lost.tag, p)
			if p.want == nil && before == refused.Load() {
				t.Fatal("no attempt on lost exit for denied request")
			}
		}
		_ = refuse.Close()
		<-done

		launchExit(lost)
		run("restored", g)
		run("restored", normal)
		run("restored", neighbor)
	}
	if entryPID() != pid {
		t.Fatal("entry changed during exit loss")
	}
	if squad != nil {
		if handover {
			changed := *hops
			changed.RoutingRules = squad.Restricted.RoutingRules
			staged := 0
			if adapter.ApplyEntryDrawing(ctx, raw(changed), squad.Restricted.Policy, func() error { staged++; return nil }) != nil || staged != 1 || entryPID() != pid {
				t.Fatal("direction change not applied")
			}
			if _, _, ok := adapter.EntryDrawingProof(raw(changed), squad.Restricted.Policy, false); !ok {
				t.Fatal("direction proof unavailable")
			}
			run("first-revoked", probe{variant, "google.test", nil, false})
			run("plain-revoked", probe{scoped, "google.test", nil, false})
			run("second-retained", probe{secondVariant, "google.test", profiles[special], false})
			run("plain-retained", probe{retained, "google.test", special, false})
			run("neighbor-retained", neighbor)
		}
		reduced := *hops
		reduced.RoutingRules = squad.After.RoutingRules
		staged := 0
		if err := adapter.ApplyEntryDrawing(ctx, raw(reduced), squad.After.Policy, func() error { staged++; return nil }); err != nil || staged != 1 || entryPID() != pid {
			t.Fatal("squad change not applied live")
		}
		if _, _, ok := adapter.EntryDrawingProof(raw(reduced), squad.After.Policy, false); !ok {
			t.Fatal("missing squad proof")
		}
		for _, stale := range []xrayClient{variant, secondVariant} {
			run("revoked-google", probe{stale, "google.test", nil, false})
			run("revoked-base", probe{stale, "control.test", nil, false})
		}
		run("foreign-after", probe{forged, "google.test", nil, false})
		run("foreign-second-after", probe{secondForged, "google.test", nil, false})
		run("ordinary-after", g)
		run("second-after", probe{retained, "google.test", special, false})
		run("neighbor-after", neighbor)
		run("control-after", normal)
		if entryPID() != pid {
			t.Fatal("squad changed process")
		}
		if handover {
			verify(19)
		} else {
			verify(13)
		}
		return
	}
	first := holdNoAdsStream(t, scoped, proxies[scoped.ID], target, special.source, special.dest)
	second := holdNoAdsStream(t, other, proxies[other.ID], target, base.source, base.dest)
	for _, held := range []*noAdsHTTPStream{first, second} {
		name, _, _ := net.SplitHostPort(held.host)
		if held == first {
			expected[name] = special
		} else {
			expected[name] = base
		}
	}
	want := map[string]dto.LiveAddress{
		scoped.Email: {Address: clientIPs[scoped.Email]},
		other.Email:  {Address: clientIPs[other.Email]},
	}
	noAdsSessions(t, ctx, adapter, want)
	run("other-direction-before", probe{retained, "google.test", special, true})
	run("old-direct-before", probe{scoped, "direct.invalid", entry, false})
	reduced := *hops
	reduced.RoutingRules = doors([]string{other.Email})
	reducedPolicy := json.RawMessage(os.Getenv("ICESLAB_NO_ADS_REDUCED"))
	staged := 0
	if err := adapter.ApplyEntryDrawing(ctx, raw(reduced), reducedPolicy, func() error { staged++; return nil }); err != nil || staged != 1 || entryPID() != pid {
		t.Fatal("live entry change failed")
	}
	if _, _, ok := adapter.EntryDrawingProof(raw(reduced), reducedPolicy, false); !ok {
		t.Fatal("missing reduced entry proof")
	}
	run("stale-route-google", probe{scoped, "google.test", nil, true})
	run("stale-route-direct", probe{scoped, "direct.invalid", nil, false})
	run("stale-route-base", probe{scoped, "control.test", nil, false})
	run("other-direction-after", probe{retained, "google.test", special, true})
	run("neighbor-after-reduction", neighbor)
	first.roundTrip(t, "after direction removal")
	second.roundTrip(t, "after direction removal")
	if adapter.RemoveUser(scoped.Email) != nil || entryPID() != pid {
		t.Fatal("live removal failed or restarted entry")
	}
	first.roundTrip(t, "lingering")
	second.roundTrip(t, "retained")
	want[scoped.Email] = dto.LiveAddress{Address: clientIPs[scoped.Email], Removed: true}
	observed := noAdsSessions(t, ctx, adapter, want)
	run("live-retained", neighbor)
	run("live-removed-second", probe{retained, "google.test", nil, true})
	run("live-removed-google", probe{scoped, "google.test", nil, true})
	run("live-removed-base", probe{scoped, "control.test", nil, false})
	if adapter.RemoveUser(scoped.Email) != nil || entryPID() != pid {
		t.Fatal("removal replay changed entry")
	}
	first.roundTrip(t, "after denial")
	second.roundTrip(t, "after denial")
	// Explicit lab-wide cleanup. This scope intentionally closes both
	// users' old connections. It is never a side effect of RemoveUser.
	restart := dto.RestartSessions{Ticket: observed.Ticket, Scope: "all-xray-connections", Engine: "xray", Email: scoped.Email, Address: clientIPs[other.Email]}
	if ok, err := adapter.RestartSessions(ctx, restart); err != nil || ok || entryPID() != pid {
		t.Fatal("foreign address allowed reset")
	}
	first.roundTrip(t, "foreign refusal")
	second.roundTrip(t, "foreign refusal")
	restart.Address = clientIPs[scoped.Email]
	if ok, err := adapter.RestartSessions(ctx, restart); err != nil || !ok {
		t.Fatal("operator session reset not confirmed")
	}
	nextPID := entryPID()
	if nextPID == pid {
		t.Fatal("reset did not replace entry")
	}
	first.requireClosed(t)
	second.requireClosed(t)
	noAdsSessions(t, ctx, adapter, nil)
	if ok, err := adapter.RestartSessions(ctx, restart); err != nil || ok || entryPID() != nextPID {
		t.Fatal("reset ticket replay")
	}
	run("retained-before", neighbor)
	run("removed-second", probe{retained, "google.test", nil, true})
	run("removed-google", probe{scoped, "google.test", nil, true})
	run("removed-base", probe{scoped, "control.test", nil, false})
	run("retained-after", neighbor)
	verify(13)
}
