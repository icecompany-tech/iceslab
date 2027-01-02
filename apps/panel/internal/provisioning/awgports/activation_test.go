package awgports

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"net/netip"
	"testing"
	"time"
)

func TestPortObservation(t *testing.T) {
	r := Request{ID: uuid.New(), DeviceID: uuid.New(), AttemptID: uuid.New(), GrantVersion: 1, DeviceRevision: 1, DeliveryRevision: 1, RouteRevision: 1, Transport: "tcp", First: 65534, Last: 65535, PeerFirst: 31011}
	p := Proof{PublicIP: netip.MustParseAddr("192.0.2.4"), PeerIP: netip.MustParseAddr("10.0.0.4"), LocalIP: netip.MustParseAddr("10.77.0.4"), RouteDeadline: time.Now().Add(time.Minute)}
	a := Application{Publication: Publication{Request: r, Proof: p, Installation: uuid.New(), Generation: uuid.New()}, Intent: [32]byte{1}, Leaf: [32]byte{2}}
	var previous []PortObservation
	tries := 0
	run := func(ctx context.Context, mode string) error {
		_, e := a.Observe(ctx, func(_ context.Context, c PortChallenge) ([]PortObservation, error) {
			tries++
			if c.Installation != a.Installation || c.Reservation != r.ID || c.Device != r.DeviceID || c.Nonce == uuid.Nil || len(c.Ports) != 2 || c.Ports[1].Public.Port() != 65535 || c.Ports[1].Peer.Port() != 31012 {
				t.Fatal("challenge target")
			}
			if mode == "mutate" {
				c.Ports[1].Peer = c.Ports[0].Peer
			}
			var rows []PortObservation
			for i, pair := range c.Ports {
				observer := netip.AddrPortFrom(netip.MustParseAddr("198.51.100.2"), uint16(51000+i))
				rows = append(rows, PortObservation{Transport: c.Transport, Observer: observer, Source: observer, Receiver: pair.Peer, Reply: pair.Public, AtPeer: pair.ToPeer, AtObserver: pair.ToObserver})
			}
			switch mode {
			case "ok":
				previous = rows
			case "replay":
				return previous, nil
			case "short":
				return rows[:1], nil
			case "long":
				return append(rows, rows[1]), nil
			case "swapped":
				rows[0], rows[1] = rows[1], rows[0]
			case "reply":
				rows[1].Reply = netip.AddrPortFrom(p.LocalIP, 65535)
			case "peer":
				rows[1].Receiver = rows[0].Receiver
			case "source":
				rows[1].Source = rows[0].Source
			case "self":
				rows[1].Observer = rows[1].Receiver
				rows[1].Source = rows[1].Receiver
			case "wrong-leg":
				rows[1].AtPeer = rows[1].AtObserver
			case "transport":
				rows[1].Transport = "udp"
			case "missing":
				rows[1].AtObserver = uuid.Nil
			}
			return rows, nil
		})
		return e
	}
	if run(t.Context(), "ok") != nil {
		t.Fatal("valid pair rejected")
	}
	for _, mode := range []string{"replay", "short", "long", "swapped", "reply", "peer", "source", "self", "wrong-leg", "transport", "missing", "mutate"} {
		n := tries
		if !errors.Is(run(t.Context(), mode), ErrChanged) || tries != n+1 {
			t.Fatal(mode)
		}
	}
	n := tries
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(run(ctx, "ok"), ErrChanged) {
		t.Fatal("canceled")
	}
	a.Proof.RouteDeadline = time.Now()
	if !errors.Is(run(t.Context(), "ok"), ErrChanged) || tries != n {
		t.Fatal("expired")
	}
}
