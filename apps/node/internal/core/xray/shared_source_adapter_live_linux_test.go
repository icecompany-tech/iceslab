//go:build linux

package xray

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestLiveSharedSourceAdapterPreservesSurvivingGrants(t *testing.T) {
	if os.Getenv("ICESLAB_SHARED_SOURCE_ADAPTER_LIVE") != "1" {
		t.Skip("opt-in: requires private user/net namespaces and the pinned Xray payload")
	}
	verifyXHTTPLiveIsolation(t)
	verifySharedSourceLoopback(t)
	if os.Getenv("ICESLAB_XHTTP_XRAY_SHA256") != sharedSourceXraySHA256 {
		t.Fatal("the launcher did not supply the pinned Xray payload SHA256")
	}
	bin := verifyXHTTPLiveBinary(t)
	port, api := freePort(t), freePort(t)
	if port == api {
		t.Fatal("fixture ports must be distinct")
	}
	a := New(Config{ConfigPath: filepath.Join(t.TempDir(), "server.json"), BinaryPath: bin,
		Inbound: InboundConfig{ListenHost: "127.0.0.1", ApiPort: api}}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() {
		if err := a.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if a.CoreVersion() != "26.3.27" || a.SharedSourceReady() {
		t.Fatal("unexpected pre-configuration Xray state")
	}
	dns, err := json.Marshal(dto.DnsCfg{Servers: []dto.DnsServer{{Address: "127.0.0.1"}}})
	if err != nil || a.ApplyDns(dns) != nil {
		t.Fatal("cannot configure loopback DNS")
	}
	if err := a.ApplyIdentifiedInbound(sharedSourceBinding, port, []byte(`{"security":"none","subprotocol":"vless"}`)); err != nil {
		t.Fatal(err)
	}
	if !a.SharedSourceReady() {
		t.Fatal("running native Xray with a suitable binding did not advertise support")
	}
	const marker = "through-shared-adapter:"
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
		t.Fatal("marker requires IPv4 loopback")
	}
	var socks [len(sharedSourceUsers)]int
	for i, u := range sharedSourceUsers {
		socks[i] = freePort(t)
		cfg := fmt.Sprintf(`{
  "log":{"loglevel":"none"},
  "inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"socks","settings":{"udp":false}}],
  "outbounds":[{"protocol":"vless",
    "settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]},
    "streamSettings":{"network":"raw","security":"none"}}]
}`, socks[i], port, u.XrayUUID)
		startSharedSourceCore(t, bin, fmt.Sprintf("adapter-client-%d", i+1), []byte(cfg), socks[i])
	}
	ips := [...]string{sharedSourcePoolIP, sharedSourcePoolIP, sharedSourceSecondIP}
	firstDeadline := time.Now().Add(5 * time.Second)
	secondDeadline := time.Now().Add(15 * time.Second)
	deadlines := [...]time.Time{firstDeadline, secondDeadline, secondDeadline}
	for i, u := range sharedSourceUsers {
		if err := a.AddUserOnSourceLease(u, sharedSourceBinding, ips[i], 3, deadlines[i]); err != nil {
			t.Fatalf("grant %d: %v", i+1, err)
		}
	}
	assertClient := func(i int) {
		t.Helper()
		got, err := getThroughSocks(socks[i], targetAddr)
		if err != nil || got != marker+ips[i] {
			t.Fatalf("client %d did not reach the marker from its assigned source", i+1)
		}
		t.Logf("client %d via %s", i+1, ips[i])
	}
	assertDenied := func(i int) {
		t.Helper()
		before := hits.Load()
		if _, err := socksGet(socks[i], targetAddr); err == nil || hits.Load() != before {
			t.Fatalf("client %d reached the marker after expiry or removal", i+1)
		}
		t.Logf("client %d denied without a marker hit", i+1)
	}
	for i := range sharedSourceUsers {
		assertClient(i)
	}
	first, second, third := sharedSourceUsers[0], sharedSourceUsers[1], sharedSourceUsers[2]
	a.mu.Lock()
	oldProc, oldLifetime := a.proc, a.procLifetime
	pid := oldProc.PID()
	a.mu.Unlock()
	if err := a.AddUserOnSourceLease(second, sharedSourceBinding, ips[1], 4, time.Now().Add(30*time.Second)); err != nil || oldProc.PID() != pid {
		t.Fatal("same-source renewal did not retain the running Xray process")
	}
	if err := a.AddUserOnSourceLease(second, sharedSourceBinding, ips[1], 3, secondDeadline); !errors.Is(err, errSourceLease) {
		t.Fatal("old revision could supersede the renewal")
	}
	select {
	case <-oldLifetime.Done():
	case <-time.After(7 * time.Second):
		t.Fatal("renewing a peer extended the first user's process deadline")
	}
	if err := a.ExpirePersonalSourceLease(first.UserID, 3); err != nil {
		t.Fatal(err)
	}
	if err := a.ExpirePersonalSourceLease(second.UserID, 3); err != nil {
		t.Fatal(err)
	}
	assertClient(1)
	assertClient(2)
	assertDenied(0)
	if err := a.RemoveUser(third.UserID); err != nil {
		t.Fatal(err)
	}
	if err := a.AddUserOn(third, []string{sharedSourceBinding}); !errors.Is(err, errSourceScope) {
		t.Fatal("ordinary roster reopened the revoked source binding")
	}
	assertClient(1)
	assertDenied(2)
}
