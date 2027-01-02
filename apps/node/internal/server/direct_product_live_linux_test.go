package server

import (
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
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestDirectXrayRetirementRefusalDoesNotAcknowledgePush(t *testing.T) {
	recordFirewall(t)
	a := &retirementCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s := newServerWith(t, a)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	first := inboundFor("xray", "xray")
	keep := first
	keep.ID = "kept-binding"
	applyRetirementPush(t, s, []dto.InboundDto{first, keep}, 200)
	a.failRetain = true
	refused := entryCall(t, s, "/applyInbounds", dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{keep}}, "", 503)
	var failure dto.ErrorResponse
	if err := json.Unmarshal(refused.Body.Bytes(), &failure); err != nil || failure.Error != "ADAPTER_FAILED" {
		t.Fatal("expected an unconfirmed Xray retirement")
	}
	if s.accepted[keep.ID] != nil {
		t.Fatal("failed retirement left an acknowledged grant scope")
	}
	a.failRetain = false
	applyRetirementPush(t, s, []dto.InboundDto{keep}, 200)
	if s.accepted[keep.ID] != a {
		t.Fatal("the surviving binding was not confirmed after retry")
	}
}

// TestLiveDirectProductBindingReconciliation exercises the exact inlet IDs the
// panel has already authorized. The fixture does not provision a private exit.
func TestLiveDirectProductBindingReconciliation(t *testing.T) {
	if os.Getenv("ICESLAB_DIRECT_PRODUCT_LIVE") != "1" {
		t.Skip("opt-in: needs pinned Xray 26.3.27 in isolated loopback namespaces")
	}
	binary := directProductCore(t)
	recordFirewall(t)
	dir := t.TempDir()
	const (
		bindingA           = "aaaaaaaa-1111-4000-8000-000000000001"
		bindingB           = "bbbbbbbb-2222-4000-8000-000000000002"
		alice              = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		bob                = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		newAliceCredential = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		unknown            = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
		marker             = "direct-product-loopback-fixture"
	)
	var hits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, marker)
	}))
	t.Cleanup(target.Close)
	var reservations []*net.TCPListener
	reserve := func() int {
		t.Helper()
		l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		reservations = append(reservations, l)
		return l.Addr().(*net.TCPAddr).Port
	}
	portA, portB, management, absent := reserve(), reserve(), reserve(), reserve()
	type probe struct {
		user string
		port int
	}
	var clients []*http.Client
	var listeners, outbounds, rules []map[string]any
	for i, p := range []probe{{alice, portA}, {alice, portB}, {bob, portA}, {bob, portB}, {newAliceCredential, portB}, {alice, absent}, {newAliceCredential, portA}} {
		socks := reserve()
		in, out := "in-"+strconv.Itoa(i), "out-"+strconv.Itoa(i)
		listeners = append(listeners, map[string]any{"listen": "127.0.0.1", "port": socks, "tag": in, "protocol": "socks"})
		outbounds = append(outbounds, map[string]any{
			"tag": out, "protocol": "vless",
			"settings": map[string]any{"vnext": []any{map[string]any{
				"address": "127.0.0.1", "port": p.port, "users": []any{map[string]string{"id": p.user, "encryption": "none"}},
			}}},
			"streamSettings": map[string]string{"network": "raw", "security": "none"},
		})
		rules = append(rules, map[string]any{"type": "field", "inboundTag": []string{in}, "outboundTag": out})
		transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(socks))}), DisableKeepAlives: true}
		t.Cleanup(transport.CloseIdleConnections)
		clients = append(clients, &http.Client{Transport: transport, Timeout: time.Second})
	}
	for _, l := range reservations {
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	clientPath := filepath.Join(dir, "client.json")
	clientConfig := map[string]any{
		"log": map[string]string{"loglevel": "none"}, "inbounds": listeners, "outbounds": outbounds,
		"routing": map[string]any{"rules": rules},
	}
	if err := os.WriteFile(clientPath, entryJSON(clientConfig), 0600); err != nil {
		t.Fatal("cannot write the synthetic client config")
	}
	clientProcess := exec.CommandContext(t.Context(), binary, "run", "-c", clientPath)
	clientProcess.Stdout, clientProcess.Stderr = io.Discard, io.Discard
	if err := clientProcess.Start(); err != nil {
		t.Fatal("cannot start the isolated client")
	}
	t.Cleanup(func() { _ = clientProcess.Process.Kill(); _ = clientProcess.Wait() })
	start := func() (*Server, *xray.Adapter) {
		t.Helper()
		a := xray.New(xray.Config{BinaryPath: binary, ConfigPath: filepath.Join(dir, "server.json"),
			Inbound: xray.InboundConfig{ListenHost: "127.0.0.1", ApiPort: management}}, slog.New(slog.DiscardHandler))
		if a.CoreVersion() != "26.3.27" {
			t.Fatal("expected Xray 26.3.27")
		}
		t.Cleanup(func() { _ = a.Stop(context.Background()) })
		s := newServerWith(t, a)
		s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
		s.revisions = newUserRevisionStore(s.cfg.InboundsStorePath)
		s.cfg.AWGAbsent = func() bool { return true }
		return s, a
	}
	inbound := func(id string, port int, configID string) dto.InboundDto {
		cfg := map[string]string{"security": "none", "network": "raw", "subprotocol": "vless"}
		if configID != "" {
			cfg["inboundId"] = configID
		}
		return dto.InboundDto{ID: id, Protocol: dto.ProtocolXray, Port: port, Config: entryJSON(cfg)}
	}
	a, b := inbound(bindingA, portA, bindingA), inbound(bindingB, portB, "")
	s, engine := start()
	push := func(s *Server, bindings ...dto.InboundDto) {
		t.Helper()
		entryCall(t, s, "/applyInbounds", dto.ApplyInboundsRequest{Inbounds: bindings}, "", 200)
	}
	grant := func(user, credential string, ids *[]string, revision int64) reconcileRequest {
		return reconcileRequest{UserID: user, Revision: revision, Add: entryJSON(dto.AddUserRequest{
			UserID: user, Username: user, InboundIDs: ids, Credentials: dto.ProtocolCredentials{XrayUUID: credential},
		})}
	}
	send := func(s *Server, req reconcileRequest, status int) {
		t.Helper()
		requireAWGMarker(t, entryCall(t, s, "/v2/reconcileUser", req, "", status), status == 200)
	}
	fetch := func(index int) bool {
		res, err := clients[index].Get(target.URL)
		if err != nil {
			return false
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 128))
		closeErr := res.Body.Close()
		return err == nil && closeErr == nil && res.StatusCode == http.StatusOK && string(body) == marker
	}
	allow := func(index int, phase string) {
		t.Helper()
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
			if fetch(index) {
				return
			}
		}
		t.Fatalf("%s: allowed profile %d did not reach the marker", phase, index)
	}
	deny := func(index int, phase string) {
		t.Helper()
		before := hits.Load()
		if fetch(index) || hits.Load() != before {
			t.Fatalf("%s: denied profile %d reached the marker", phase, index)
		}
	}

	left, right, invalid, empty := []string{bindingA}, []string{bindingB}, []string{unknown}, []string{}
	push(s, a, b)
	send(s, grant(alice, alice, &left, 10), 200)
	send(s, grant(bob, bob, &right, 11), 200)
	allow(0, "initial A")
	allow(3, "initial B")
	deny(1, "Alice on B")
	deny(2, "Bob on A")
	deny(5, "unknown listener")
	send(s, grant(alice, alice, nil, 11), 400)
	send(s, grant(alice, alice, &empty, 11), 400)
	allow(0, "malformed update left the prior exact grant")
	deny(1, "empty scope did not widen the grant")
	t.Log("each initial profile reached its exact inbound; swapped, absent and empty scopes stayed closed")

	push(s, b)
	deny(0, "retired A")
	allow(3, "retirement leaves B")
	push(s, a, b)
	deny(0, "recreated A has no cached grant")
	allow(3, "recreation leaves Bob on B")
	send(s, grant(alice, alice, &left, 12), 200)
	allow(0, "fresh exact grant to recreated A")
	send(s, grant(alice, alice, &invalid, 13), 503)
	deny(0, "unknown scope removed the former grant")
	deny(1, "unknown scope did not fall back to B")
	t.Log("retired and recreated inbound did not retain its old grant; unknown binding removed the prior access")

	send(s, grant(alice, alice, &left, 14), 200)
	allow(0, "grant before replacement")
	replace := grant(alice, newAliceCredential, &right, 15)
	send(s, replace, 200)
	allow(4, "replacement B with new credential")
	deny(0, "old credential on former A")
	deny(1, "old credential on B")
	deny(6, "new credential on former A")
	revoke := reconcileRequest{UserID: alice, Revision: 16}
	send(s, revoke, 200)
	deny(4, "absolute revoke")
	allow(3, "revocation leaves Bob")

	if err := engine.Stop(t.Context()); err != nil {
		t.Fatal("cannot stop the first isolated server")
	}
	restored, _ := start()
	restored.restoreFromStore(t.Context())
	send(restored, replace, 409)
	send(restored, revoke, 200)
	send(restored, grant(bob, bob, &right, 11), 200)
	allow(3, "Bob after restart")
	deny(0, "old A profile after restart")
	deny(4, "revoked B profile after restart")
	t.Log("replacement removed the old UUID; absolute revoke survived restart while Bob retained B")
}

func directProductCore(t *testing.T) string {
	t.Helper()
	return isolatedProductCore(t, []string{"lo"})
}

func isolatedProductCore(t *testing.T, links []string) string {
	t.Helper()
	for _, kind := range []string{"user", "net"} {
		parent := os.Getenv("ICESLAB_DIRECT_PRODUCT_PARENT_" + strings.ToUpper(kind) + "_NS")
		active, err := os.Readlink("/proc/self/ns/" + kind)
		if err != nil || !strings.HasPrefix(parent, kind+":[") || !strings.HasSuffix(parent, "]") || active == parent {
			t.Fatal("the fixture requires new user and network namespaces")
		}
	}
	uidMap, err := os.ReadFile("/proc/self/uid_map")
	ids := strings.Fields(string(uidMap))
	if err != nil || os.Geteuid() != 0 || len(ids) != 3 || ids[0] != "0" || ids[1] == "0" || ids[2] != "1" {
		t.Fatal("the fixture requires a non-root host UID mapped to root in the namespace")
	}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != len(links) {
		t.Fatal("unexpected fixture interfaces")
	}
	for _, name := range links {
		i, err := net.InterfaceByName(name)
		if err != nil || i.Flags&net.FlagUp == 0 {
			t.Fatal("missing active fixture interface")
		}
	}
	for _, family := range []string{"-4", "-6"} {
		raw, err := exec.CommandContext(t.Context(), "ip", "-j", family, "route", "show", "table", "all", "default").Output()
		var routes []json.RawMessage
		if err != nil || json.Unmarshal(raw, &routes) != nil || routes == nil || len(routes) != 0 {
			t.Fatal("cannot confirm a routing table without a default route")
		}
	}
	binary := os.Getenv("XRAY_BIN")
	if !filepath.IsAbs(binary) {
		t.Fatal("XRAY_BIN must name the pinned local binary")
	}
	return binary
}
