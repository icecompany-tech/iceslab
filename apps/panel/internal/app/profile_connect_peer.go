package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/netip"
	"strconv"
	"time"
)

// Only stand-operator approved service bindings can be contacted. Neither
// profile edits nor DNS changes can redirect a check to a different peer.
type profileConnectPeer struct {
	peers map[string]string
	roots *x509.CertPool
}

func (p profileConnectPeer) Probe(ctx context.Context, t ProfileConnectTarget) (ProfileConnectResult, error) {
	var result ProfileConnectResult
	switch ctx.Err() {
	case context.Canceled:
		return result, context.Canceled
	case context.DeadlineExceeded:
		return result, context.DeadlineExceeded
	}
	key := net.JoinHostPort(t.Endpoint, strconv.Itoa(int(t.Port)))
	addr, err := netip.ParseAddrPort(p.peers[key])
	if err != nil || t.Port <= 0 || int32(addr.Port()) != t.Port || addr.Addr().Zone() != "" || addr.Addr().IsUnspecified() || addr.Addr().IsMulticast() {
		return result, ErrProfileConnectEndpointNotApproved
	}
	mode := t.Probe
	if mode == "" {
		mode = "tcp"
		if isTLSProfile(t.Protocol) {
			mode = "tls"
		}
	}
	if mode != "tcp" && mode != "tls" {
		return result, ErrProfileConnectEndpointNotApproved
	}
	started := time.Now()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr.String())
	if err != nil {
		return result, ErrProfileConnectProbe
	}
	defer func() { _ = conn.Close() }()
	if mode == "tls" {
		name := t.Endpoint
		if t.SNI != nil && *t.SNI != "" {
			name = *t.SNI
		}
		client := tls.Client(conn, &tls.Config{ServerName: name, RootCAs: p.roots, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}})
		if err := client.HandshakeContext(ctx); err != nil {
			return result, ErrProfileConnectProbe
		}
		state := client.ConnectionState()
		version := tls.VersionName(state.Version)
		result.TLSVersion = &version
		if state.NegotiatedProtocol != "" {
			result.ALPN = &state.NegotiatedProtocol
		}
		if len(state.PeerCertificates) > 0 {
			cn := state.PeerCertificates[0].Subject.CommonName
			if cn != "" {
				result.CertCN = &cn
			}
		}
	}
	elapsed := int(time.Since(started).Milliseconds())
	result.LatencyMS = &elapsed
	result.OK = true
	return result, nil
}
