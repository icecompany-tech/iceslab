package server

import (
	"bytes"
	"context"
	"encoding/json"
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
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type personalSourceProfile struct {
	user                                core.User
	binding, localIP                    string
	host, network, security, encryption string
	port                                int
}

// The raw subscription is a credential, including on parse failures. Never
// include it, the handoff path, or Xray's process output in diagnostics.
func readPersonalSourceProfile(t *testing.T) personalSourceProfile {
	t.Helper()
	const limit = 8192
	path := os.Getenv("ICESLAB_E4_HANDOFF_FILE")
	if !filepath.IsAbs(path) {
		t.Fatal("expected an absolute handoff path")
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode() != 0600 || before.Size() <= 0 || before.Size() > limit {
		t.Fatal("expected a bounded regular 0600 handoff file")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("cannot open handoff")
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Fatal("cannot close handoff")
		}
	}()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || info.Mode() != 0600 || info.Size() != before.Size() {
		t.Fatal("handoff changed before reading")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		t.Fatal("invalid handoff length")
	}
	// Reuse the server's exact-object decoder to reject extra, duplicate,
	// missing and null fields, and trailing JSON values.
	fields, err := readGREObject(bytes.NewReader(data), "schema", "uri", "bindingId", "userId", "localIp", "nodeId")
	if err != nil || string(fields["schema"]) != "1" {
		t.Fatal("invalid handoff schema")
	}
	field := func(key string) string {
		t.Helper()
		var value string
		if json.Unmarshal(fields[key], &value) != nil || value == "" {
			t.Fatal("invalid handoff field")
		}
		return value
	}
	user, binding, node := field("userId"), field("bindingId"), field("nodeId")
	for _, s := range []string{user, binding, node} {
		id, err := uuid.Parse(s)
		if err != nil || id == uuid.Nil || id.String() != s {
			t.Fatal("invalid handoff UUID")
		}
	}
	localIP := field("localIp")
	if localIP != "10.77.0.11" {
		t.Fatal("unexpected personal source")
	}
	raw := field("uri")
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(raw, "vless://"+user+"@") || u.Scheme != "vless" ||
		u.User == nil || u.User.String() != user || u.Host != "127.0.0.1:443" || u.Path != "" {
		t.Fatal("expected the issued loopback VLESS endpoint")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port != 443 {
		t.Fatal("invalid subscription port")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) != 3 || len(q["type"]) != 1 || len(q["security"]) != 1 || len(q["encryption"]) != 1 ||
		(q.Get("type") != "raw" && q.Get("type") != "tcp") || q.Get("security") != "none" || q.Get("encryption") != "none" {
		t.Fatal("unexpected VLESS transport options")
	}
	return personalSourceProfile{
		user:    core.User{UserID: user, Username: "personal", XrayUUID: u.User.Username()},
		binding: binding, localIP: localIP, host: u.Hostname(), port: port,
		network: q.Get("type"), security: q.Get("security"), encryption: q.Get("encryption"),
	}
}

// Each credential gets its own client process and a single VLESS outbound.
// New SOCKS connections after removal cannot reuse an authenticated stream.
func personalSourceClient(t *testing.T, binary string, profile personalSourceProfile) (*http.Client, func() bool) {
	t.Helper()
	port := revisionTCPPort(t)
	cfg := map[string]any{
		"log":      map[string]string{"loglevel": "none"},
		"inbounds": []any{map[string]any{"listen": "127.0.0.1", "protocol": "socks", "port": port}},
		"outbounds": []any{map[string]any{
			"protocol": "vless",
			"settings": map[string]any{"vnext": []any{map[string]any{
				"address": profile.host, "port": profile.port,
				"users": []any{map[string]string{"id": profile.user.XrayUUID, "encryption": profile.encryption}},
			}}},
			"streamSettings": map[string]string{"network": profile.network, "security": profile.security},
		}},
	}
	path := filepath.Join(t.TempDir(), "client.json")
	if err := os.WriteFile(path, entryJSON(cfg), 0600); err != nil {
		t.Fatal("cannot prepare client")
	}
	cmd := exec.CommandContext(t.Context(), binary, "run", "-c", path)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal("cannot start client")
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ready := func() bool {
		conn, err := net.DialTimeout("tcp4", addr, 200*time.Millisecond)
		if err != nil {
			return false
		}
		return conn.Close() == nil
	}
	for until := time.Now().Add(5 * time.Second); !ready(); time.Sleep(25 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("client SOCKS listener unavailable")
		}
	}
	tr := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: addr}), DisableKeepAlives: true}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: time.Second}, ready
}

func awaitPersonalSourceWithdrawal(t *testing.T) {
	t.Helper()
	base := os.Getenv("ICESLAB_E4_HANDOFF_FILE")
	if _, err := os.Lstat(base + ".withdraw"); !os.IsNotExist(err) {
		t.Fatal("unexpected pre-existing withdrawal signal")
	}
	signal, err := os.OpenFile(base+".applied", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("cannot create application signal")
	}
	const message = "applied\n"
	n, writeErr := signal.WriteString(message)
	closeErr := signal.Close()
	if writeErr != nil || n != len(message) || closeErr != nil {
		t.Fatal("cannot write or close application signal")
	}
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-t.Context().Done():
			t.Fatal("cancelled before panel withdrawal")
		case <-timeout.C:
			t.Fatal("timed out waiting for panel withdrawal")
		case <-tick.C:
			info, err := os.Lstat(base + ".withdraw")
			if os.IsNotExist(err) {
				continue
			}
			if err != nil || !info.Mode().IsRegular() {
				t.Fatal("invalid withdrawal signal")
			}
			return
		}
	}
}

func TestLivePersonalSourceSubscription(t *testing.T) {
	if os.Getenv("ICESLAB_DIRECT_PRODUCT_LIVE") != "1" {
		t.Skip("opt-in: requires a synthetic panel handoff and pinned Xray in isolated loopback namespaces")
	}
	binary := directProductCore(t)
	recordFirewall(t)
	p := readPersonalSourceProfile(t)
	const absent = "10.77.0.12"
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal("cannot inspect isolated loopback")
	}
	found := false
	for _, addr := range addrs {
		ip, _, err := net.ParseCIDR(addr.String())
		if err != nil || ip.String() == absent {
			t.Fatal("expected an unassigned control address")
		}
		if addr.String() == p.localIP+"/32" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing personal source on isolated loopback")
	}

	const marker = "personal-source-proof/"
	var hits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, marker+host)
	}))
	t.Cleanup(target.Close)
	if target.Listener.Addr().(*net.TCPAddr).IP.String() != "127.0.0.1" {
		t.Fatal("expected IPv4 loopback marker")
	}
	a := xray.New(xray.Config{BinaryPath: binary, ConfigPath: filepath.Join(t.TempDir(), "server.json"),
		Inbound: xray.InboundConfig{ListenHost: p.host, ApiPort: revisionTCPPort(t)}}, slog.New(slog.DiscardHandler))
	if a.CoreVersion() != "26.3.27" {
		t.Fatal("expected pinned Xray 26.3.27")
	}
	t.Cleanup(func() {
		if a.Stop(context.Background()) != nil {
			t.Error("cannot stop server")
		}
	})
	cfg := entryJSON(map[string]string{"subprotocol": "vless", "network": p.network, "security": p.security})
	if a.ApplyIdentifiedInbound(p.binding, p.port, cfg) != nil {
		t.Fatal("cannot apply VLESS binding")
	}
	ordinary := p
	other := uuid.NewString()
	ordinary.user = core.User{UserID: other, Username: "ordinary", XrayUUID: other}
	if a.AddUserOn(ordinary.user, []string{p.binding}) != nil {
		t.Fatal("cannot add ordinary user")
	}
	if a.AddUserOnSource(p.user, p.binding, p.localIP) != nil {
		t.Fatal("cannot add personal user")
	}
	private, privateReady := personalSourceClient(t, binary, p)
	control, _ := personalSourceClient(t, binary, ordinary)
	allow := func(c *http.Client, source, phase string) {
		t.Helper()
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
			res, err := c.Get(target.URL)
			if err != nil {
				continue
			}
			body, err := io.ReadAll(io.LimitReader(res.Body, 128))
			closeErr := res.Body.Close()
			if err != nil || closeErr != nil || res.StatusCode != http.StatusOK || string(body) != marker+source {
				t.Fatalf("%s: unexpected marker or peer address", phase)
			}
			return
		}
		t.Fatalf("%s: marker unavailable", phase)
	}
	deny := func(c *http.Client, ready func() bool, phase string) {
		t.Helper()
		if !ready() {
			t.Fatalf("%s: client is not listening", phase)
		}
		before := hits.Load()
		for range 2 {
			res, err := c.Get(target.URL)
			if err == nil {
				_ = res.Body.Close()
				t.Fatalf("%s: unexpected HTTP response", phase)
			}
		}
		if !ready() {
			t.Fatalf("%s: client stopped", phase)
		}
		if hits.Load() != before {
			t.Fatalf("%s: request reached the marker", phase)
		}
	}
	allow(private, p.localIP, "personal")
	allow(control, p.host, "ordinary")
	awaitPersonalSourceWithdrawal(t)
	server := newServerWith(t, a)
	server.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	server.revisions = newUserRevisionStore(server.cfg.InboundsStorePath)
	server.cfg.AWGAbsent = func() bool { return true }
	// Mirror entryCall without printing response bodies on a status mismatch.
	// Successful receipts echo the handoff user ID.
	reconcile := func(req reconcileRequest, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/reconcileUser", bytes.NewReader(entryJSON(req)))
		w := httptest.NewRecorder()
		server.routes().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("reconciliation returned HTTP %d, want %d", w.Code, want)
		}
		if want == http.StatusConflict {
			var refusal dto.ErrorResponse
			if json.Unmarshal(w.Body.Bytes(), &refusal) != nil || refusal.Error != "STALE_REVISION" {
				t.Fatal("late grant failed without the stale revision refusal")
			}
			return
		}
		var ack struct {
			OK       bool   `json:"ok"`
			UserID   string `json:"userId"`
			Revision int64  `json:"revision"`
		}
		if json.Unmarshal(w.Body.Bytes(), &ack) != nil || !ack.OK || ack.UserID != req.UserID || ack.Revision != req.Revision || w.Header().Get(awgReceiptHeader) != "1" {
			t.Fatal("missing or mismatched withdrawal receipt")
		}
	}
	revoke := reconcileRequest{UserID: p.user.UserID, Revision: 2}
	reconcile(revoke, http.StatusOK)
	allow(control, p.host, "ordinary after removal")
	deny(private, privateReady, "revoked")
	allow(control, p.host, "ordinary after revoked attempts")
	late := reconcileRequest{UserID: p.user.UserID, Revision: 1, Add: entryJSON(dto.AddUserRequest{
		UserID: p.user.UserID, Username: p.user.Username, InboundIDs: &[]string{p.binding},
		Credentials: dto.ProtocolCredentials{XrayUUID: p.user.XrayUUID},
	})}
	reconcile(late, http.StatusConflict)
	deny(private, privateReady, "late grant")
	reconcile(revoke, http.StatusOK)
	deny(private, privateReady, "repeated withdrawal")
	allow(control, p.host, "ordinary after replay")

	// No network changes: a missing source may be refused at admission or
	// at dial time. It must never fall back to ordinary egress.
	missing := p
	third := uuid.NewString()
	missing.user = core.User{UserID: third, Username: "unassigned", XrayUUID: third}
	negative, negativeReady := personalSourceClient(t, binary, missing)
	if a.AddUserOnSource(missing.user, p.binding, absent) != nil {
		t.Log("unassigned source refused at admission")
	}
	allow(control, p.host, "ordinary with missing source")
	deny(negative, negativeReady, "missing source")
	deny(private, privateReady, "still revoked")
	allow(control, p.host, "ordinary after missing source")
}
