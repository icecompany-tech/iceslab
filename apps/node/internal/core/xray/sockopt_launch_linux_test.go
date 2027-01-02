//go:build linux

package xray

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestLiveSockoptLaunchRefusal(t *testing.T) {
	if os.Getenv("ICESLAB_XHTTP_LIVE") != "1" {
		t.Skip("opt-in: requires isolated loopback and pinned Xray 26.3.27")
	}
	verifyXHTTPLiveIsolation(t)
	bin := verifyXHTTPLiveBinary(t)

	blocker := listenSockoptBlocker(t)
	endpoint := blocker.Addr().String()
	port := blocker.Addr().(*net.TCPAddr).Port
	target, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("cannot bind the SOCKS echo origin")
	}
	t.Cleanup(func() { _ = target.Close() })
	const marker = "sockopt-launch-echo"
	serveSockoptEcho(t, target, marker)

	// Observe the pinned child's bind error without emitting its address or log.
	bindRefused := make(chan struct{}, 1)
	bindFailure := "listen tcp " + endpoint + ": bind: address already in use"
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.MessageKey && attr.Value.Kind() == slog.KindString &&
				strings.Contains(attr.Value.String(), bindFailure) {
				select {
				case bindRefused <- struct{}{}:
				default:
				}
			}
			return attr
		},
	}))
	a := New(Config{
		ConfigPath: filepath.Join(t.TempDir(), "server.json"), BinaryPath: bin,
		Inbound: InboundConfig{ApiPort: freePort(t), ListenHost: "127.0.0.1"},
	}, logger)
	stop := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.Stop(ctx); err != nil {
			t.Error("cannot stop the synthetic Xray adapter")
		}
	}
	t.Cleanup(stop)
	if a.CoreVersion() != "26.3.27" {
		t.Fatal("unexpected core version")
	}
	if err := a.AddUser(core.User{UserID: "sockopt-launch-fixture", Username: "alice", XrayUUID: alice.ID}); err != nil {
		t.Fatal("cannot register synthetic SOCKS user")
	}
	wire := sockoptWire(`,"tcpUserTimeout":3000`)
	var parsed xrayInboundCfgWire
	if err := json.Unmarshal(wire, &parsed); err != nil || parsed.InboundID == "" {
		t.Fatal("sockopt fixture lacks an inbound identity")
	}
	keep := []string{parsed.InboundID}
	checkSockoptBlocker(t, blocker)
	// The first Apply on an unprovisioned adapter is the live launch path.
	// An earlier Start on an empty adapter can legitimately return nil.
	applyErr := a.ApplyInbound(port, wire)
	if applyErr == nil || !errors.Is(applyErr, syscall.EADDRINUSE) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		select {
		case <-bindRefused:
			if applyErr == nil {
				t.Error("ApplyInbound reported success despite Xray's bind failure")
			}
		case <-ctx.Done():
			if applyErr == nil {
				t.Error("ApplyInbound reported success while the inbound port was held")
			} else {
				t.Error("ApplyInbound refusal was not tied to Xray's bind failure")
			}
		}
	}
	checkSockoptBlocker(t, blocker)

	// Quiesce the supervisor while the blocker is still held so a background
	// respawn cannot pass the recovery check on behalf of the repeated Apply.
	stop()
	if err := blocker.Close(); err != nil {
		t.Fatal("cannot release the synthetic port blocker")
	}
	if err := a.ApplyInbound(port, wire); err != nil {
		t.Fatal("repeated ApplyInbound did not recover after the port was released")
	}
	firstStream := sockoptExchange(t, port, target.Addr(), marker, "after-bind-release")
	a.mu.Lock()
	firstProc := a.proc
	a.mu.Unlock()
	if firstProc == nil || firstProc.PID() <= 0 || !firstProc.Running() {
		t.Fatal("successful ApplyInbound did not leave a live Xray process")
	}
	firstPID := firstProc.PID()
	assertHeldSockoptEcho(t, firstStream, "held-before-reapply")
	if err := a.ApplyInbound(port, wire); err != nil {
		t.Fatal("same ApplyInbound changed a live configuration")
	}
	a.mu.Lock()
	repeatedProc := a.proc
	a.mu.Unlock()
	if repeatedProc == nil || repeatedProc.PID() != firstPID || !repeatedProc.Running() {
		t.Fatal("same ApplyInbound restarted the live Xray process")
	}
	assertHeldSockoptEcho(t, firstStream, "held-after-reapply")
	a.ScopePush(keep)
	if err := a.ApplyInbound(port, wire); err != nil {
		t.Fatal("identified batch ApplyInbound changed a live configuration")
	}
	a.mu.Lock()
	batchProc := a.proc
	a.mu.Unlock()
	if batchProc == nil || batchProc.PID() != firstPID || !batchProc.Running() {
		t.Fatal("identified batch ApplyInbound changed the live Xray process")
	}
	assertHeldSockoptEcho(t, firstStream, "held-after-batch-apply")
	if err := a.RetainInbounds(keep); err != nil {
		t.Fatal("identified batch RetainInbounds refused a live listener")
	}
	a.mu.Lock()
	retainedProc := a.proc
	a.mu.Unlock()
	if retainedProc == nil || retainedProc.PID() != firstPID || !retainedProc.Running() {
		t.Fatal("identified batch RetainInbounds changed the live Xray process")
	}
	assertHeldSockoptEcho(t, firstStream, "held-after-batch-retain")
	if err := firstStream.Close(); err != nil {
		t.Fatal("close first SOCKS echo stream")
	}
	if err := a.Stop(t.Context()); err != nil {
		t.Fatal("Stop after a successful ApplyInbound failed")
	}
	a.mu.Lock()
	stoppedProc := a.proc
	a.mu.Unlock()
	if stoppedProc != nil && stoppedProc.Running() {
		t.Fatal("Stop left an active Xray process")
	}
	targetAfterStop, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("cannot bind the second Xray echo origin")
	}
	t.Cleanup(func() { _ = targetAfterStop.Close() })
	const markerAfterStop = "sockopt-launch-echo-after-stop"
	serveSockoptEcho(t, targetAfterStop, markerAfterStop)
	if err := a.ApplyInbound(port, wire); err != nil {
		t.Fatal("same ApplyInbound did not relaunch Xray after Stop")
	}
	a.mu.Lock()
	secondProc := a.proc
	a.mu.Unlock()
	if secondProc == nil || secondProc.PID() <= 0 || !secondProc.Running() || secondProc.PID() == firstPID {
		t.Fatal("same ApplyInbound did not create a new live Xray process")
	}
	secondPID := secondProc.PID()
	stream := sockoptExchange(t, port, targetAfterStop.Addr(), markerAfterStop, "after-stop-relaunch")
	defer stream.Close()
	_, options := readXraySockoptConfig(t, a.cfg.ConfigPath, port)
	if options["tcpUserTimeout"] != 3000 {
		t.Fatal("the recovered inbound lacks the requested TCP user timeout")
	}
	a.ScopePush(keep)
	if err := a.ApplyInbound(port, wire); err != nil {
		t.Fatal("second identified batch ApplyInbound failed")
	}
	a.mu.Lock()
	secondBatchProc := a.proc
	a.mu.Unlock()
	if secondBatchProc == nil || secondBatchProc.PID() != secondPID || !secondBatchProc.Running() {
		t.Fatal("second identified batch ApplyInbound changed the live Xray process")
	}
	if err := a.Stop(t.Context()); err != nil {
		t.Fatal("Stop before the negative identified batch failed")
	}
	if err := a.RetainInbounds(keep); !errors.Is(err, errXrayTCPReady) {
		t.Fatal("identified batch RetainInbounds accepted a stopped listener")
	}
	if err := a.ApplyInbound(port, wire); err != nil {
		t.Fatal("identified batch ApplyInbound did not recover after failed RetainInbounds")
	}
	a.mu.Lock()
	thirdProc := a.proc
	a.mu.Unlock()
	if thirdProc == nil || thirdProc.PID() <= 0 || thirdProc.PID() == secondPID || !thirdProc.Running() {
		t.Fatal("identified batch recovery did not create a new live Xray process")
	}
	batchStream := sockoptExchange(t, port, targetAfterStop.Addr(), markerAfterStop, "after-negative-batch")
	defer batchStream.Close()
	checkSockoptBatchWithdrawal(t)
}

func assertHeldSockoptEcho(t *testing.T, stream net.Conn, nonce string) {
	t.Helper()
	if err := stream.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal("set held SOCKS echo deadline")
	}
	if _, err := io.WriteString(stream, nonce); err != nil {
		t.Fatal("write held SOCKS echo")
	}
	echo := make([]byte, len(nonce))
	if _, err := io.ReadFull(stream, echo); err != nil || string(echo) != nonce {
		t.Fatal("held SOCKS echo changed")
	}
	if err := stream.SetDeadline(time.Time{}); err != nil {
		t.Fatal("clear held SOCKS echo deadline")
	}
}

func listenSockoptBlocker(t *testing.T) *net.TCPListener {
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
	// net.ListenConfig does not enable SO_REUSEPORT.
	l, err := cfg.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("cannot reserve the test port without socket reuse")
	}
	t.Cleanup(func() { _ = l.Close() })
	return l.(*net.TCPListener)
}

func checkSockoptBlocker(t *testing.T, blocker *net.TCPListener) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	if err := blocker.SetDeadline(deadline); err != nil {
		t.Fatal("cannot set the blocker probe deadline")
	}
	dialer := net.Dialer{Deadline: deadline}
	client, err := dialer.DialContext(t.Context(), "tcp4", blocker.Addr().String())
	if err != nil {
		t.Fatal("port blocker did not accept a loopback connection")
	}
	defer client.Close()
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal("cannot bound the blocker probe")
	}
	for {
		conn, err := blocker.AcceptTCP()
		if err != nil {
			t.Fatal("the original port blocker no longer accepts connections")
		}
		// Avoid putting the exclusively held test port in TIME_WAIT.
		if err := conn.SetLinger(0); err != nil {
			_ = conn.Close()
			t.Fatal("cannot set the blocker connection's close mode")
		}
		if conn.RemoteAddr().String() != client.LocalAddr().String() {
			_ = conn.Close()
			continue
		}
		defer conn.Close()
		if err := conn.SetWriteDeadline(deadline); err != nil {
			t.Fatal("cannot bound the blocker response")
		}
		const marker = "sockopt-port-blocker"
		if _, err := io.WriteString(conn, marker); err != nil {
			t.Fatal("the original port blocker did not respond")
		}
		response := make([]byte, len(marker))
		if _, err := io.ReadFull(client, response); err != nil || string(response) != marker {
			t.Fatal("the original port blocker response was not observed")
		}
		return
	}
}
