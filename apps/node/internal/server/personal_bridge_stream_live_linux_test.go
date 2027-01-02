//go:build linux

package server

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type bridgeStream struct {
	ctx            context.Context
	probe          chan byte
	pulses         chan byte
	upstreamClosed chan time.Time
	clientClosed   chan bridgeStreamEnd
	probing        atomic.Bool
	withdrawalAt   atomic.Pointer[time.Time]
}

type bridgeStreamEnd struct {
	at   time.Time
	peer bool
}

// openBridgeStream leaves one request open through the caller's isolated
// Xray client. Only the peer, not an HTTP timeout, can end a successful probe.
func openBridgeStream(t *testing.T, client *http.Client, source string) *bridgeStream {
	t.Helper()
	return openBridgeStreamWithContinuity(t, client, source, false)
}

func openBridgeStreamWithContinuity(t *testing.T, client *http.Client, source string, continuity bool) *bridgeStream {
	t.Helper()
	ip, err := netip.ParseAddr(source)
	if client == nil || err != nil || !ip.Is4() || ip.String() != source {
		t.Fatal("invalid bridge stream fixture")
	}
	ctx, cancel := context.WithCancel(t.Context())
	pulses := []byte{'a', 'b'}
	if continuity {
		pulses = []byte{'a', 'r', 'b'}
	}
	b := &bridgeStream{
		ctx: ctx, probe: make(chan byte, 1), pulses: make(chan byte, len(pulses)),
		upstreamClosed: make(chan time.Time, 1), clientClosed: make(chan bridgeStreamEnd, 1),
	}
	var accepted atomic.Bool
	marker := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if r.Method != http.MethodGet || r.URL.Path != "/stream" ||
			err != nil || host != source || !accepted.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		send := func(pulse string) bool {
			_, err := io.WriteString(w, pulse)
			return err == nil && http.NewResponseController(w).Flush() == nil
		}
		if send(string(pulses[0])) {
		probeLoop:
			for _, pulse := range pulses[1:] {
				select {
				case requested := <-b.probe:
					if requested != pulse || !send(string(pulse)) {
						break probeLoop
					}
				case <-r.Context().Done():
					break probeLoop
				case <-ctx.Done():
					break probeLoop
				}
			}
		}
		// Keep the response unfinished after every probe.
		select {
		case <-r.Context().Done():
			if ctx.Err() == nil {
				b.upstreamClosed <- time.Now()
			}
		case <-ctx.Done():
		}
	}))
	addr, ok := marker.Listener.Addr().(*net.TCPAddr)
	if !ok || addr.IP.String() != "127.0.0.1" {
		cancel()
		marker.Close()
		t.Fatal("expected an IPv4 loopback stream marker")
	}
	marker.Config.ErrorLog = log.New(io.Discard, "", 0)
	marker.Start()
	readerDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		marker.CloseClientConnections()
		marker.Close()
		select {
		case <-readerDone:
		case <-time.After(3 * time.Second):
			t.Error("bridge stream reader did not stop during cleanup")
		}
	})
	streamClient := *client
	streamClient.Timeout = 0
	go func() {
		defer close(readerDone)
		report := func(peer bool) {
			b.clientClosed <- bridgeStreamEnd{at: time.Now(), peer: peer && ctx.Err() == nil}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, marker.URL+"/stream", nil)
		if err != nil {
			report(false)
			return
		}
		res, err := streamClient.Do(req)
		if err != nil {
			report(false)
			return
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK {
			report(false)
			return
		}
		var buf [1]byte
		for _, pulse := range pulses {
			if _, err := io.ReadFull(res.Body, buf[:]); err != nil || buf[0] != pulse {
				report(false)
				return
			}
			b.pulses <- buf[0]
		}
		_, err = io.ReadFull(res.Body, buf[:])
		report(errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET))
	}()
	if !b.waitPulse('a') {
		t.Fatal("bridge stream did not deliver its first marker")
	}
	return b
}

func (b *bridgeStream) waitPulse(want byte) bool {
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case got := <-b.pulses:
		return got == want
	case <-b.upstreamClosed:
	case <-b.clientClosed:
	case <-b.ctx.Done():
	case <-timer.C:
	}
	return false
}

// CheckContinuity exercises an earlier pulse without recording a withdrawal witness.
func (b *bridgeStream) CheckContinuity(t *testing.T, phase string) {
	t.Helper()
	if b == nil || b.probing.Load() {
		t.Fatal("missing bridge stream or withdrawal already started")
	}
	b.probe <- 'r'
	if !b.waitPulse('r') {
		t.Fatalf("bridge stream did not survive %s", phase)
	}
	select {
	case <-b.upstreamClosed:
	case <-b.clientClosed:
	case <-b.ctx.Done():
	default:
		if !b.probing.Load() {
			return
		}
	}
	t.Fatalf("bridge stream closed or withdrawal started during %s continuity check", phase)
}

// BeforeWithdrawal challenges the same response from the HTTP handler just
// before RemoveUser. This hook must never terminate the handler with Fatal.
func (b *bridgeStream) BeforeWithdrawal(t *testing.T) {
	t.Helper()
	if b == nil || !b.probing.CompareAndSwap(false, true) {
		t.Error("missing or repeated bridge stream withdrawal probe")
		return
	}
	b.probe <- 'b'
	if !b.waitPulse('b') {
		t.Error("bridge stream was not live before withdrawal")
		return
	}
	at := time.Now()
	select {
	case <-b.upstreamClosed:
	case <-b.clientClosed:
	case <-b.ctx.Done():
	default:
		b.withdrawalAt.Store(&at)
		return
	}
	t.Error("bridge stream ended before withdrawal")
}

// Only a disconnect after the challenge and before the actual monotonic
// grant deadline can prove revocation. The panel marker may arrive later.
func bridgeWithdrawalInTime(start, ack, deadline, ended time.Time, grace time.Duration) bool {
	return !ack.Before(start) && ack.Before(deadline) && !ended.Before(start) &&
		ended.Before(deadline) && !ended.After(ack.Add(grace))
}

// CheckClosed requires independently observed server and client closure.
// A canceled fixture or expiration of either proof window is a test failure.
func (b *bridgeStream) CheckClosed(t *testing.T, ack, deadline time.Time) {
	t.Helper()
	if b == nil {
		t.Fatal("missing bridge stream")
	}
	start := b.withdrawalAt.Load()
	if start == nil || b.ctx.Err() != nil {
		t.Fatal("missing live stream witness before withdrawal")
	}
	if ack.Before(*start) || !ack.Before(deadline) {
		t.Fatal("withdrawal was not acknowledged inside the active grant")
	}
	upstream, ok := bridgeEndBefore(b.ctx, b.upstreamClosed, ack.Add(time.Second))
	if !ok || !bridgeWithdrawalInTime(*start, ack, deadline, upstream, time.Second) {
		t.Fatal("bridge upstream did not disconnect inside the withdrawal window")
	}
	client, ok := bridgeEndBefore(b.ctx, b.clientClosed, ack.Add(3*time.Second))
	if !ok || !client.peer || !bridgeWithdrawalInTime(*start, ack, deadline, client.at, 3*time.Second) || b.ctx.Err() != nil {
		t.Fatal("bridge client had no genuine EOF or reset in the withdrawal window")
	}
}

// The ACK is recorded before marker delivery. If both the timer and the
// buffered event are ready, retain the event for the timestamp check.
func bridgeEndBefore[T any](ctx context.Context, events <-chan T, limit time.Time) (T, bool) {
	var zero T
	timer := time.NewTimer(time.Until(limit))
	defer timer.Stop()
	select {
	case event := <-events:
		return event, true
	case <-ctx.Done():
		return zero, false
	case <-timer.C:
		select {
		case event := <-events:
			return event, true
		default:
			return zero, false
		}
	}
}
