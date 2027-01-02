package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

func TestNativeGREInventoryMTLS(t *testing.T) {
	var calls atomic.Int32
	source := func(context.Context) (nativegre.NativeGREInventory, error) {
		calls.Add(1)
		return nativeGREInventoryFixture(), nil
	}
	for _, h2 := range []bool{false, true} {
		protocol := "HTTP/1.1"
		if h2 {
			protocol = "HTTP/2.0"
		}
		t.Run(protocol, func(t *testing.T) {
			url, pinned, other := serveNativeGREInventory(t, Config{NativeGREInventory: source}, h2)
			for _, tc := range []struct {
				name, method, suffix string
				cert                 []tls.Certificate
				body                 io.Reader
				status               int
			}{
				{name: "wrong pin", method: "GET", cert: other.Certificates, status: 403},
				{name: "no cert", method: "GET"},
				{name: "query", method: "GET", suffix: "?inspection=1", cert: pinned.Certificates, status: 400},
				{name: "bare query", method: "GET", suffix: "?", cert: pinned.Certificates, status: 400},
				{name: "wrong method", method: "HEAD", cert: pinned.Certificates, status: 405},
				{name: "known body", method: "GET", cert: pinned.Certificates, body: strings.NewReader("{}"), status: 400},
				{name: "unknown length body", method: "GET", cert: pinned.Certificates, body: struct{ io.Reader }{strings.NewReader("{}")}, status: 400},
				{name: "snapshot", method: "GET", cert: pinned.Certificates, status: 200},
			} {
				t.Run(tc.name, func(t *testing.T) {
					clientTLS := pinned.Clone()
					clientTLS.Certificates = tc.cert
					client := nativeGREInventoryTestClient(t, clientTLS, h2)
					req, err := http.NewRequestWithContext(t.Context(), tc.method, url+tc.suffix, tc.body)
					if err != nil {
						t.Fatal(err)
					}
					res, err := client.Do(req)
					if tc.status == 0 && err != nil {
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					raw := readNativeGREInventoryTestResponse(t, res, tc.status)
					if res.Proto != protocol {
						t.Fatalf("protocol = %s, want %s", res.Proto, protocol)
					}
					if tc.status == http.StatusMethodNotAllowed && res.Header.Get("Allow") != http.MethodGet {
						t.Fatal("missing GET Allow header")
					}
					if tc.status == http.StatusOK {
						got, err := nativegre.DecodeNativeGREInventory(raw, nativeGRETestFence().NodeID, time.Now().UTC())
						if err != nil || got.NativeGREv1 || got.Revision != "1" {
							t.Fatalf("unexpected snapshot or capability: %v", err)
						}
					}
				})
			}
		})
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("source read %d times, expected only the two authorized bodyless reads", got)
	}
}

func TestNativeGREInventorySnapshotAndCapability(t *testing.T) {
	fence := nativeGRETestFence()
	matching := nativeGREInventoryTestControl(t, fence.NodeID, fence.Generation, &nativeGREHTTPJournal{})
	wrongNode := nativeGREInventoryTestControl(t, uuid.New(), fence.Generation, &nativeGREHTTPJournal{})
	wrongGeneration := nativeGREInventoryTestControl(t, fence.NodeID, uuid.New(), &nativeGREHTTPJournal{})

	for _, tc := range []struct {
		name       string
		control    *nativegre.Control
		mutate     func(*nativegre.NativeGREInventory)
		noSource   bool
		sourceErr  bool
		status     int
		capability bool
	}{
		{name: "no source", noSource: true, status: 503},
		{name: "source error", sourceErr: true, status: 503},
		{name: "stale", mutate: func(s *nativegre.NativeGREInventory) {
			s.ObservedAt = s.ObservedAt.Add(-nativegre.NativeGREInventoryMaxAge)
		}, status: 503},
		{name: "incomplete", mutate: func(s *nativegre.NativeGREInventory) { s.Resources.Tunnels = nil }, status: 503},
		{name: "wrong snapshot node", mutate: func(s *nativegre.NativeGREInventory) { s.NodeID = uuid.New() }, status: 503},
		{name: "wrong resource node", mutate: func(s *nativegre.NativeGREInventory) { s.Resources.NodeID = uuid.New() }, status: 503},
		{name: "no control", status: 200},
		{name: "unconfigured control", control: &nativegre.Control{}, status: 200},
		{name: "wrong executor node", control: wrongNode, status: 200},
		{name: "wrong executor generation", control: wrongGeneration, status: 200},
		{name: "source declines", control: matching, mutate: func(s *nativegre.NativeGREInventory) { s.NativeGREv1 = false }, status: 200},
		{name: "matching configured executor", control: matching, status: 200, capability: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{NativeGRE: tc.control}
			if !tc.noSource {
				cfg.NativeGREInventory = func(context.Context) (nativegre.NativeGREInventory, error) {
					if tc.sourceErr {
						return nativegre.NativeGREInventory{}, errors.New("synthetic private source failure")
					}
					snapshot := nativeGREInventoryFixture()
					if tc.mutate != nil {
						tc.mutate(&snapshot)
					}
					return snapshot, nil
				}
			}
			url, pinned, _ := serveNativeGREInventory(t, cfg, false)
			client := nativeGREInventoryTestClient(t, pinned, false)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw := readNativeGREInventoryTestResponse(t, res, tc.status)
			if tc.status == http.StatusOK {
				got, err := nativegre.DecodeNativeGREInventory(raw, fence.NodeID, time.Now().UTC())
				if err != nil || got.NativeGREv1 != tc.capability || got.Generation != fence.Generation {
					t.Fatalf("unexpected snapshot or capability: %v", err)
				}
			}
		})
	}
}

func TestNativeGREInventoryManagedClaimsMTLS(t *testing.T) {
	fence := nativeGRETestFence()
	digest := sha256.Sum256([]byte("synthetic native GRE plan"))
	for _, tc := range []struct {
		name     string
		phase    nativegre.Phase
		expired  bool
		retained bool
		changed  bool
		status   int
	}{
		{name: "no control", status: 503},
		{name: "prepared", phase: nativegre.Prepared, status: 200},
		{name: "closed", phase: nativegre.Closed, status: 503},
		{name: "retained closed", phase: nativegre.Closed, expired: true, retained: true, status: 200},
		{name: "retained active", phase: nativegre.Active, retained: true, status: 503},
		{name: "retained later revoke", phase: nativegre.Closed, retained: true, changed: true, status: 503},
		{name: "retained no control", retained: true, status: 503},
		{name: "expired", phase: nativegre.Active, expired: true, status: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := nativeGREInventoryFixture()
			resources := snapshot.Resources
			resources.Tables = []uint32{301}
			snapshot.Managed = []nativegre.NativeGREManagedClaim{{
				LinkID: fence.LinkID, AttemptID: fence.AttemptID, Revision: "1",
				PlanSHA256: hex.EncodeToString(digest[:]), Resources: resources,
			}}
			if tc.retained {
				r := snapshot.Resources
				r.Tunnels = []nativegre.NativeGRETunnelClaim{{LocalOuter: netip.MustParseAddr("192.0.2.1"), RemoteOuter: netip.MustParseAddr("192.0.2.2"), Key: 700}}
				r.Addresses = []netip.Addr{netip.MustParseAddr("10.80.0.0")}
				r.Routes = []netip.Prefix{netip.MustParsePrefix("10.81.1.0/24")}
				snapshot.Retained, snapshot.Managed = snapshot.Managed, nil
				snapshot.Retained[0].Resources = r
			}
			cfg := Config{NativeGREInventory: func(context.Context) (nativegre.NativeGREInventory, error) {
				return snapshot, nil
			}}
			journal := &nativeGREHTTPJournal{}
			if tc.phase != 0 {
				deadline := snapshot.ObservedAt.Add(10 * time.Second)
				if tc.expired {
					deadline = snapshot.ObservedAt
				}
				journal.record = nativegre.Record{
					Owner: nativegre.Owner{
						Slot: nativegre.Slot{Namespace: 1, NodeID: fence.NodeID, LinkID: fence.LinkID},
						Side: nativegre.EntrySide, Generation: fence.Generation, AttemptID: fence.AttemptID,
						Revision: 1, Digest: digest,
					},
					Phase: tc.phase, ValidUntil: deadline,
				}
				if tc.changed {
					journal.record.Owner.Revision++
				}
				cfg.NativeGRE = nativeGREInventoryTestControl(t, fence.NodeID, fence.Generation, journal)
			}
			url, pinned, _ := serveNativeGREInventory(t, cfg, false)
			client := nativeGREInventoryTestClient(t, pinned, false)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw := readNativeGREInventoryTestResponse(t, res, tc.status)
			if journal.writes != 0 {
				t.Fatal("inventory changed the journal")
			}
			if tc.status == http.StatusOK {
				got, err := nativegre.DecodeNativeGREInventory(raw, fence.NodeID, time.Now().UTC())
				if tc.retained {
					if err != nil || !got.NativeGREv1 || len(got.Managed) != 0 || len(got.Retained) != 1 || got.Retained[0].LinkID != fence.LinkID || !slices.Equal(got.Retained[0].Resources.Routes, snapshot.Retained[0].Resources.Routes) {
						t.Fatalf("retained claim changed: %v", err)
					}
					return
				}
				if err != nil || !got.NativeGREv1 || len(got.Managed) != 1 ||
					got.Managed[0].LinkID != fence.LinkID || !slices.Equal(got.Managed[0].Resources.Tables, []uint32{301}) {
					t.Fatalf("valid managed claim was not preserved: %v", err)
				}
			}
		})
	}
}
func nativeGREInventoryFixture() nativegre.NativeGREInventory {
	fence := nativeGRETestFence()
	return nativegre.NativeGREInventory{
		Schema: nativegre.NativeGREInventorySchema, NodeID: fence.NodeID, Generation: fence.Generation,
		Revision: "1", ObservedAt: time.Now().UTC(), NativeGREv1: true,
		Resources: nativegre.NativeGRELocalResources{
			NodeID: fence.NodeID, Tunnels: []nativegre.NativeGRETunnelClaim{},
			Routes: []netip.Prefix{}, Addresses: []netip.Addr{}, SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{},
			Tables: []uint32{}, Priorities: []uint32{},
		},
	}
}

func nativeGREInventoryTestControl(t *testing.T, nodeID, generation uuid.UUID, journal nativegre.Journal) *nativegre.Control {
	t.Helper()
	backend := nativeGREUnusedBackends{}
	executor, err := nativegre.NewExecutor(nativegre.Endpoint{Namespace: 1, NodeID: nodeID, Generation: generation},
		backend, backend, journal)
	if err != nil {
		t.Fatal(err)
	}
	control, err := nativegre.NewControl(executor, func(context.Context, nativegre.NativeGREFence) (nativegre.Admission, error) {
		t.Error("inventory must not call admission inspection")
		return nativegre.Admission{}, nativegre.ErrNativeGREInvalid
	}, backend)
	if err != nil {
		t.Fatal(err)
	}
	return control
}

func serveNativeGREInventory(t *testing.T, cfg Config, h2 bool) (string, *tls.Config, *tls.Config) {
	t.Helper()
	pld, pinned := shutdownTLS(t)
	peer, other := shutdownTLS(t)
	pld.NodeID = nativeGRETestFence().NodeID.String()
	cfg.Payload, cfg.Logger = pld, slog.New(slog.DiscardHandler)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(pld.CACertPem)) || !roots.AppendCertsFromPEM([]byte(peer.CACertPem)) {
		t.Fatal("invalid synthetic client roots")
	}
	server := httptest.NewUnstartedServer(s.routes())
	server.EnableHTTP2 = h2
	server.TLS = &tls.Config{
		Certificates: pinned.Certificates, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12,
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server.URL + nativegre.NativeGREInventoryPath, pinned, other
}

func nativeGREInventoryTestClient(t *testing.T, config *tls.Config, h2 bool) *http.Client {
	t.Helper()
	transport := &http.Transport{TLSClientConfig: config, ForceAttemptHTTP2: h2, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 3 * time.Second}
}

func readNativeGREInventoryTestResponse(t *testing.T, res *http.Response, want int) []byte {
	t.Helper()
	body, err := io.ReadAll(res.Body)
	if err := errors.Join(err, res.Body.Close()); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("HTTP status = %d, want %d; cache-control = %q", res.StatusCode, want, res.Header.Get("Cache-Control"))
	}
	if want != http.StatusOK && (strings.Contains(string(body), "nodeId") || strings.Contains(string(body), "synthetic private")) {
		t.Fatal("inventory or internal error leaked on refusal")
	}
	return body
}
