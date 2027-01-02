//go:build linux

package server

import (
	"testing"
	"time"
)

func TestBridgeWithdrawalBounds(t *testing.T) {
	// ACK, server and client are timestamped before panel-side assertions.
	// Even if the file marker is delayed past both timers, buffered proof
	// must be judged by its timestamp and not by select's random winner.
	for range 32 {
		ack := time.Now().Add(-5 * time.Second)
		start := ack.Add(-time.Millisecond)
		stream := bridgeStream{ctx: t.Context(), upstreamClosed: make(chan time.Time, 1), clientClosed: make(chan bridgeStreamEnd, 1)}
		stream.withdrawalAt.Store(&start)
		stream.upstreamClosed <- ack.Add(50 * time.Millisecond)
		stream.clientClosed <- bridgeStreamEnd{at: ack.Add(80 * time.Millisecond), peer: true}
		stream.CheckClosed(t, ack, ack.Add(time.Minute))
	}

	start := time.Now()
	ack := start.Add(200 * time.Millisecond)
	deadline := ack.Add(20 * time.Second)
	limit := ack.Add(time.Second)
	for _, test := range []struct {
		end, expiry time.Time
		ok          bool
	}{
		{start.Add(-1), deadline, false}, {start, deadline, true},
		{limit, deadline, true}, {limit.Add(1), deadline, false},
		{ack, ack, false}, {start, ack, false}, {ack.Add(time.Millisecond), ack.Add(time.Millisecond), false},
	} {
		if bridgeWithdrawalInTime(start, ack, test.expiry, test.end, time.Second) != test.ok {
			t.Fatal("withdrawal confused a late disconnect or lease expiry with an explicit revoke")
		}
	}
}
