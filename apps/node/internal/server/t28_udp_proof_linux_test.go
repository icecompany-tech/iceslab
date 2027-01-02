//go:build linux

package server

import (
	"bytes"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

func t28PrepareUDPWithdrawalProof(t *testing.T, via func(origin, credential string) t28Tunnel, ownerKey, controlKey string, healthy func() bool) (checkWithdrawal, checkControl func()) {
	t.Helper()
	origin, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("start UDP withdrawal origin")
	}
	hits := make(chan uuid.UUID, 8)
	result := make(chan error, 1)
	go func() {
		var packet [17]byte
		for {
			n, peer, err := origin.ReadFromUDP(packet[:])
			if err == nil && (n != 16 || !peer.IP.IsLoopback()) {
				result <- errors.New("invalid UDP withdrawal datagram")
				return
			}
			if err == nil {
				select {
				case hits <- uuid.UUID(packet[:16]):
					// Publish the arrival before echoing so a successful read
					// cannot hide a missing or unexpected origin hit.
				default:
					result <- errors.New("unexpected UDP withdrawal arrivals")
					return
				}
				_, err = origin.WriteToUDP(packet[:n], peer)
			}
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					err = nil
				}
				result <- err
				return
			}
		}
	}()
	t.Cleanup(func() {
		if origin.Close() != nil {
			t.Error("close UDP withdrawal origin")
		}
		if <-result != nil {
			t.Error("UDP withdrawal origin failed")
		}
		if len(hits) != 0 {
			t.Error("unexpected late UDP withdrawal origin hit")
		}
	})

	direct := origin.LocalAddr().String()
	owner := via(direct, ownerKey)
	control := via(direct, controlKey)
	if owner.endpoint == direct || control.endpoint == direct || owner.endpoint == control.endpoint {
		t.Fatal("UDP withdrawal requires distinct tunnel endpoints")
	}
	allow := func(endpoint string) {
		t.Helper()
		conn := t28DialUDPWithdrawal(t, endpoint)
		defer conn.Close()
		marker := uuid.New()
		if conn.SetDeadline(time.Now().Add(2*time.Second)) != nil {
			t.Fatal("set UDP echo deadline")
		}
		if n, err := conn.Write(marker[:]); err != nil || n != len(marker) {
			t.Fatal("send UDP echo marker")
		}
		var reply [17]byte
		if n, err := conn.Read(reply[:]); err != nil || !bytes.Equal(reply[:n], marker[:]) {
			t.Fatal("UDP echo did not return the exact marker")
		}
		select {
		case hit := <-hits:
			if hit != marker {
				t.Fatal("unexpected UDP withdrawal origin marker")
			}
		default:
			t.Fatal("UDP echo was absent from the origin")
		}
	}
	checkControl = func() {
		t.Helper()
		if !control.ready() || !healthy() {
			t.Fatal("UDP control tunnel or inbound is unavailable")
		}
		allow(control.endpoint)
	}
	allow(direct)
	allow(owner.endpoint)
	checkControl()

	checkWithdrawal = func() {
		t.Helper()
		// Use a new client process and UDP socket so no established VLESS
		// session can account for the result after the withdrawal ACK.
		revoked := via(direct, ownerKey)
		if revoked.endpoint == direct || revoked.endpoint == owner.endpoint || revoked.endpoint == control.endpoint ||
			!revoked.ready() || !control.ready() || !healthy() {
			t.Fatal("UDP withdrawal requires live, distinct tunnel endpoints")
		}
		conn := t28DialUDPWithdrawal(t, revoked.endpoint)
		defer conn.Close()
		marker := uuid.New()
		if conn.SetWriteDeadline(time.Now().Add(time.Second)) != nil {
			t.Fatal("set UDP withdrawal write deadline")
		}
		if n, err := conn.Write(marker[:]); err != nil || n != len(marker) {
			t.Fatal("send fresh UDP withdrawal marker")
		}
		noReply := func() {
			t.Helper()
			if conn.SetReadDeadline(time.Now().Add(time.Second)) != nil {
				t.Fatal("set UDP withdrawal read deadline")
			}
			var reply [17]byte
			if _, err := conn.Read(reply[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal("revoked UDP probe did not time out without a reply")
			}
			if len(hits) != 0 {
				t.Fatal("revoked UDP probe reached the origin")
			}
		}
		noReply()
		allow(direct)
		checkControl()
		noReply()
		if !revoked.ready() || !control.ready() || !healthy() {
			t.Fatal("UDP fixture stopped during withdrawal verification")
		}
	}
	return checkWithdrawal, checkControl
}

func t28DialUDPWithdrawal(t *testing.T, endpoint string) *net.UDPConn {
	t.Helper()
	port := t28LoopbackPort(t, endpoint)
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal("dial UDP withdrawal endpoint")
	}
	return conn
}
