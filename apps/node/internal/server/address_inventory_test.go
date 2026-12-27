package server

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type fixtureAddressInventory struct {
	calls atomic.Int32
}

func (i *fixtureAddressInventory) Snapshot() (dto.AddressSnapshot, bool) {
	i.calls.Add(1)
	return dto.AddressSnapshot{Schema: 1, NodeID: "962263f4-092e-46f1-9ac4-7af7df5f9db8",
		Generation: "ac448a76-7a70-4100-bfd7-34b6496ed78f", Revision: "1", ObservedAt: "2026-01-01T00:00:00Z",
		Addresses: []dto.AddressObservation{}, Routes: []dto.AddressRoute{}}, true
}

func TestAddressInventoryRequiresPinnedPanelMTLS(t *testing.T) {
	pld, panel := shutdownTLS(t)
	peerPayload, peer := shutdownTLS(t)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(pld.CACertPem))
	pool.AppendCertsFromPEM([]byte(peerPayload.CACertPem))
	fixture := &fixtureAddressInventory{}
	s, err := New(Config{Payload: pld, Logger: slog.Default(), AddressInventory: fixture})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(s.routes())
	server.TLS = &tls.Config{Certificates: panel.Certificates, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	for _, test := range []struct {
		name, method, query string
		cert                []tls.Certificate
		status              int
	}{
		{"trusted but unpinned", "GET", "", peer.Certificates, 403},
		{"no certificate", "GET", "", nil, 0},
		{"query", "GET", "?refresh=true", panel.Certificates, 400},
		{"method", "POST", "", panel.Certificates, 405},
		{"valid", "GET", "", panel.Certificates, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := panel.Clone()
			cfg.Certificates = test.cert
			transport := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
			client := &http.Client{Transport: transport, Timeout: 4 * time.Second}
			req, err := http.NewRequestWithContext(t.Context(), test.method, server.URL+dto.AddressInventoryPath+test.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := client.Do(req)
			if test.status == 0 && err != nil {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(res.Body)
			if closeErr := res.Body.Close(); closeErr != nil {
				t.Error(closeErr)
			}
			if err != nil || res.StatusCode != test.status {
				t.Fatalf("HTTP %d, err %v", res.StatusCode, err)
			}
			if test.status == 200 {
				var decoded dto.AddressSnapshot
				if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Schema != 1 || decoded.Revision != "1" ||
					decoded.Addresses == nil || decoded.Routes == nil || res.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("invalid inventory response: %s, %v", raw, err)
				}
			} else if strings.Contains(string(raw), "nodeId") {
				t.Fatal("inventory leaked in failure response")
			}
		})
	}
	if fixture.calls.Load() != 1 {
		t.Fatalf("snapshot read %d times", fixture.calls.Load())
	}
}
