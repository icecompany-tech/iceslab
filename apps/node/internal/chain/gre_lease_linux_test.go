package chain

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestGRELeaseClosesSocketsAndDoesNotExtendReplay(t *testing.T) {
	ctx := t.Context()
	gate := NewGRELeaseGate()
	path := GREPath{Interface: "gre-l3", Table: 100003, Local: netip.MustParseAddr("172.23.197.1"), Peer: netip.MustParseAddr("172.23.197.2")}
	target := netip.AddrPortFrom(path.Peer, 27003)
	client, peer := net.Pipe()
	defer peer.Close()
	defer client.Close()
	if err := peer.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	dials := 0
	gate.dial = func(_ context.Context, got GREPath, network string, addr netip.AddrPort) (net.Conn, error) {
		dials++
		if got != path || network != "tcp4" || addr != target {
			t.Fatalf("dial outside leased GRE path: %v %s %v", got, network, addr)
		}
		return client, nil
	}
	if _, err := gate.DialContext(ctx, "tcp4", target.String()); !errors.Is(err, ErrGREUnverified) || dials != 0 {
		t.Fatalf("fresh process allowed dial: %v", err)
	}
	deadline := time.Now().Add(400 * time.Millisecond)
	if err := gate.SelectGRE(ctx, path, deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.DialContext(ctx, "tcp4", "198.51.100.3:27003"); !errors.Is(err, ErrGREUnverified) || dials != 0 {
		t.Fatalf("outer/Direct dial reached the dialer: %v", err)
	}
	conn, err := gate.DialContext(ctx, "tcp4", target.String())
	if err != nil || dials != 1 {
		t.Fatalf("selected dial: %v", err)
	}
	if err := gate.SelectGRE(ctx, path, deadline.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("peer stayed connected past lease: %v", err)
	}
	if _, err := gate.DialContext(ctx, "tcp4", target.String()); !errors.Is(err, ErrGREUnverified) || dials != 1 {
		t.Fatalf("expired lease dial: %v", err)
	}
}

func TestGRELeaseClosesLateDialAfterWithdrawal(t *testing.T) {
	ctx := t.Context()
	gate := NewGRELeaseGate()
	path := GREPath{Interface: "gre-l3", Table: 100003, Local: netip.MustParseAddr("172.23.197.1"), Peer: netip.MustParseAddr("172.23.197.2")}
	client, peer := net.Pipe()
	defer peer.Close()
	defer client.Close()
	if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	gate.dial = func(context.Context, GREPath, string, netip.AddrPort) (net.Conn, error) {
		if err := gate.BlockGRE(ctx); err != nil {
			return nil, err
		}
		return client, nil // A transport which returned a socket during cancellation.
	}
	if err := gate.SelectGRE(ctx, path, time.Now().Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.DialContext(ctx, "udp4", "172.23.197.2:27003"); !errors.Is(err, ErrGREUnverified) {
		t.Fatalf("late dial escaped withdrawal: %v", err)
	}
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("withdrawal leaked a socket: %v", err)
	}
}

func TestGREActivationReplayDoesNotExtendLease(t *testing.T) {
	ctx := t.Context()
	c, attempt, _, gate, now := greActivationFixture(t)
	attempt.ValidUntil = now.Add(25 * time.Second)
	if err := c.Prepare(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	peerExpiry := now.Add(8 * time.Second)
	confirm := func(_ context.Context, a GREAttempt, p GREPhase) (GREProof, error) {
		return greMirror(a, p, peerExpiry), nil
	}
	local, err := c.Probe(ctx, attempt.ID, attempt.Revision, confirm)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Activate(ctx, local, confirm); err != nil {
		t.Fatal(err)
	}
	first := peerExpiry
	*now = now.Add(time.Second)
	peerExpiry = now.Add(15 * time.Second)
	if err := c.Prepare(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	prepared, err := c.Prepared(attempt.ID, attempt.Revision)
	if err != nil || !prepared.ExpiresAt.Equal(attempt.ValidUntil) {
		t.Fatalf("prepare replay changed expiration: %+v %v", prepared, err)
	}
	if err := c.Activate(ctx, local, confirm); err != nil || gate.calls != 1 || !gate.deadline.Equal(first) {
		t.Fatalf("activation replay extended selection: calls=%d deadline=%s err=%v", gate.calls, gate.deadline, err)
	}
	*now = first
	if err := c.Activate(ctx, local, confirm); !errors.Is(err, ErrGREUnverified) || gate.active {
		t.Fatalf("expired activation reopened: active=%v err=%v", gate.active, err)
	}
}
