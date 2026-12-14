package app

import (
	"context"
	"crypto/x509"
	"net"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestProfileConnectApprovedLocalService(t *testing.T) {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port := int32(srv.Listener.Addr().(*net.TCPAddr).Port)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	p := profileConnectPeer{peers: map[string]string{addr: addr}, roots: roots}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	target := ProfileConnectTarget{Endpoint: host, Port: port, Protocol: "xray"}
	got, err := p.Probe(ctx, target)
	if err != nil || !got.OK || got.LatencyMS == nil || got.TLSVersion == nil {
		t.Fatal("verified TLS service failed")
	}
	wrong := "invalid.fixture.test"
	target.SNI = &wrong
	if _, err := p.Probe(ctx, target); err == nil {
		t.Fatal("wrong certificate name accepted")
	}
	target = ProfileConnectTarget{Endpoint: host, Port: port, Probe: "tcp"}
	if got, err = p.Probe(ctx, target); err != nil || !got.OK || got.TLSVersion != nil {
		t.Fatal("TCP service failed")
	}
}

func TestProfileConnectPinnedPeerOnly(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	addr := listener.Addr().String()
	target := ProfileConnectTarget{Endpoint: "127.0.0.1", Port: int32(port), Probe: "tcp"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for name, peers := range map[string]map[string]string{
		"empty":       nil,
		"other host":  {"localhost:" + strconv.Itoa(port): addr},
		"other port":  {addr: "127.0.0.1:0"},
		"not literal": {addr: "localhost:" + strconv.Itoa(port)},
	} {
		t.Run(name, func(t *testing.T) {
			p := profileConnectPeer{peers: peers}
			if got, err := p.Probe(ctx, target); err != ErrProfileConnectEndpointNotApproved || got.OK {
				t.Fatal("unexpectedly accepted peer")
			}
		})
	}
	cancel()
	p := profileConnectPeer{peers: map[string]string{addr: addr}}
	if _, err := p.Probe(ctx, target); err != context.Canceled {
		t.Fatal("lost cancellation")
	}
	if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	c, err := listener.Accept()
	if err == nil {
		c.Close()
		t.Fatal("rejected check contacted listener")
	}
	if e, ok := err.(net.Error); !ok || !e.Timeout() {
		t.Fatal(err)
	}
}
