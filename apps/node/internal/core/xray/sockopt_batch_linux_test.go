//go:build linux

package xray

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func checkSockoptBatchWithdrawal(t *testing.T) {
	bin := verifyXHTTPLiveBinary(t)
	const (
		inboundA = "aaaaaaaa-1111-4000-8000-000000000001"
		inboundB = "bbbbbbbb-2222-4000-8000-000000000002"
		userID   = "sockopt-batch-fixture"
	)

	targetA, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("cannot bind the first SOCKS echo origin")
	}
	t.Cleanup(func() { _ = targetA.Close() })
	serveSockoptEcho(t, targetA, "sockopt-batch-origin-a")
	targetB, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("cannot bind the second SOCKS echo origin")
	}
	t.Cleanup(func() { _ = targetB.Close() })
	serveSockoptEcho(t, targetB, "sockopt-batch-origin-b")

	portA, portB, apiPort := batchDistinctPorts(t)
	a := New(Config{
		ConfigPath: filepath.Join(t.TempDir(), "server.json"),
		BinaryPath: bin,
		Inbound:    InboundConfig{ApiPort: apiPort, ListenHost: "127.0.0.1"},
	}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.Stop(ctx); err != nil {
			t.Error("cannot stop the batch Xray adapter")
		}
	})
	if err := a.AddUserOn(core.User{UserID: userID, Username: "alice", XrayUUID: alice.ID}, []string{inboundA, inboundB}); err != nil {
		t.Fatal("cannot register the scoped SOCKS user")
	}
	wire := func(id string) []byte {
		return []byte(`{"inboundId":"` + id + `","subprotocol":"socks","security":"none","network":"raw","tcpUserTimeout":3000}`)
	}
	if err := a.ApplyIdentifiedInbound(inboundA, portA, wire(inboundA)); err != nil {
		t.Fatal("cannot apply the first identified inbound")
	}
	if err := a.ApplyIdentifiedInbound(inboundB, portB, wire(inboundB)); err != nil {
		t.Fatal("cannot apply the second identified inbound")
	}
	tags := batchInboundTags(t, a.cfg.ConfigPath, portA, portB)
	if tags[portA] == tags[portB] {
		t.Fatal("identified inbounds did not receive distinct Xray tags")
	}
	streamA := sockoptExchange(t, portA, targetA.Addr(), "sockopt-batch-origin-a", "batch-before-a")
	if err := streamA.Close(); err != nil {
		t.Fatal("cannot close the first pre-withdrawal stream")
	}
	streamB := sockoptExchange(t, portB, targetB.Addr(), "sockopt-batch-origin-b", "batch-before-b")
	if err := streamB.Close(); err != nil {
		t.Fatal("cannot close the second pre-withdrawal stream")
	}
	if err := a.Stop(t.Context()); err != nil {
		t.Fatal("cannot stop Xray before the batch withdrawal")
	}

	blocker := listenSockoptBatchBlocker(t, portA)
	t.Cleanup(func() { _ = blocker.Close() })
	a.ScopePush([]string{inboundB})
	if err := a.ApplyIdentifiedInbound(inboundB, portB, wire(inboundB)); err != nil {
		t.Fatal("the surviving inbound was not applied while A was blocked")
	}
	if err := a.RetainInbounds([]string{inboundB}); err != nil {
		t.Fatal("batch withdrawal refused the surviving inbound")
	}
	a.mu.Lock()
	retained := a.proc
	a.mu.Unlock()
	if retained == nil || retained.PID() <= 0 || !retained.Running() {
		t.Fatal("batch withdrawal changed the surviving Xray process")
	}
	pid := retained.PID()
	checkSockoptBlocker(t, blocker)
	streamB = sockoptExchange(t, portB, targetB.Addr(), "sockopt-batch-origin-b", "batch-after-b")
	if err := streamB.Close(); err != nil {
		t.Fatal("cannot close the surviving post-withdrawal stream")
	}
	a.mu.Lock()
	afterEcho := a.proc
	a.mu.Unlock()
	if afterEcho == nil || afterEcho.PID() != pid || !afterEcho.Running() {
		t.Fatal("the surviving Xray process changed after the B echo")
	}
}

func listenSockoptBatchBlocker(t *testing.T, port int) *net.TCPListener {
	t.Helper()
	cfg := net.ListenConfig{
		Control: func(_, _ string, raw syscall.RawConn) error {
			var optionErr error
			if err := raw.Control(func(fd uintptr) {
				optionErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0)
			}); err != nil {
				return err
			}
			return optionErr
		},
	}
	for attempt := 0; attempt < 40; attempt++ {
		l, err := cfg.Listen(t.Context(), "tcp4", "127.0.0.1:"+strconv.Itoa(port))
		if err == nil {
			return l.(*net.TCPListener)
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("cannot occupy the withdrawn inbound port")
	return nil
}

func batchDistinctPorts(t *testing.T) (int, int, int) {
	t.Helper()
	for attempt := 0; attempt < 8; attempt++ {
		a, b, api := freePort(t), freePort(t), freePort(t)
		if a != b && a != api && b != api {
			return a, b, api
		}
	}
	t.Fatal("could not select distinct batch ports")
	return 0, 0, 0
}

func batchInboundTags(t *testing.T, path string, ports ...int) map[int]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("cannot read the batch Xray config")
	}
	var doc struct {
		Inbounds []struct {
			Tag  string `json:"tag"`
			Port int    `json:"port"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal("cannot decode the batch Xray config")
	}
	want := make(map[int]bool, len(ports))
	for _, port := range ports {
		want[port] = true
	}
	got := make(map[int]string, len(ports))
	for _, inbound := range doc.Inbounds {
		if want[inbound.Port] {
			got[inbound.Port] = inbound.Tag
		}
	}
	if len(got) != len(want) {
		t.Fatal("batch Xray config lacks an identified inbound")
	}
	return got
}
