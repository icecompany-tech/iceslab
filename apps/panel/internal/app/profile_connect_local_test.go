package app

import (
	"context"
	"crypto/x509"
	"net"
	"net/http/httptest"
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
