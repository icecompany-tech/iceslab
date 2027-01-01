package app

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAWGPortLookupRefusals(t *testing.T) {
	const good = `{"node":"10000000-0000-0000-0000-000000000001","generation":"10000000-0000-0000-0000-000000000002","reservation":"10000000-0000-0000-0000-000000000003","version":2,"nonce":"10000000-0000-0000-0000-000000000004"}`
	leaf := &x509.Certificate{Raw: []byte{1}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Minute)}
	try := func(want int, body string, change func(*http.Request)) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/awg/ports/lookup", bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
		r.TLS = &tls.ConnectionState{HandshakeComplete: true, Version: tls.VersionTLS13, PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: [][]*x509.Certificate{{leaf}}}
		if change != nil {
			change(r)
		}
		w := httptest.NewRecorder()
		AWGPortLookupHandler{}.ServeHTTP(w, r)
		if w.Code != want || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("lookup response %d, expected %d", w.Code, want)
		}
	}
	try(409, good, nil)
	try(403, good, func(r *http.Request) { r.TLS = nil })
	try(403, good, func(r *http.Request) { r.TLS.VerifiedChains = nil })
	try(403, good, func(r *http.Request) { r.TLS.Version = tls.VersionTLS12 })
	try(403, good, func(r *http.Request) { r.TLS.PeerCertificates = []*x509.Certificate{{Raw: []byte{2}}} })
	for _, h := range []string{"Authorization", "Cookie", "Origin"} {
		try(400, good, func(r *http.Request) { r.Header.Set(h, "x") })
	}
	try(400, good, func(r *http.Request) { r.URL.RawQuery = "x" })
	try(400, good, func(r *http.Request) { r.Method = "GET" })
	for _, raw := range []string{good + " ", good + "{}", good[:len(good)-1] + `,"version":2}`, good[:len(good)-1] + `,"plan":"fake"}`, string(bytes.ReplaceAll([]byte(good), []byte(`"version":2`), []byte(`"version":3`))), "{}"} {
		try(400, raw, nil)
	}
}
