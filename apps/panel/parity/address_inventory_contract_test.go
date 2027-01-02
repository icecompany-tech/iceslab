package parity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5/pgxpool"
	"log/slog"
)

// TestAddressInventoryContract is the local, non-network part of IP-01. It
// proves the snapshot is a replacement within one generation, that empty
// arrays are emitted, and that assessment never turns an internal address into
// a sellable resource.
func TestAddressInventoryContract(t *testing.T) {
	nodeID, generation := uuid.New(), uuid.New()
	snapshot := wire.AddressSnapshot{
		Schema: 1, NodeID: nodeID.String(), Generation: generation.String(), Revision: "42",
		ObservedAt: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
		Addresses: []wire.AddressObservation{
			{ID: uuid.NewSHA1(nodeID, []byte("eth0|10.0.0.2")).String(), Interface: "eth0", LocalIP: "10.0.0.2", PrefixLength: 24, Up: true, Kind: "host",
				Observations: []wire.AddressProbe{{Observer: "observer-a", PublicIP: "1.1.1.1", Status: "ok"}, {Observer: "observer-b", PublicIP: "1.1.1.1", Status: "ok"}},
			},
			{ID: uuid.NewSHA1(nodeID, []byte("eth1|10.0.1.2")).String(), Interface: "eth1", LocalIP: "10.0.1.2", PrefixLength: 24, Up: true, Kind: "host",
				Observations: []wire.AddressProbe{{Observer: "observer-a", PublicIP: "8.8.8.8", Status: "ok"}, {Observer: "observer-b", PublicIP: "8.8.8.8", Status: "ok"}},
			},
			{ID: uuid.NewSHA1(nodeID, []byte("docker0|172.18.0.1")).String(), Interface: "docker0", LocalIP: "172.18.0.1", PrefixLength: 16, Up: true, Kind: "container", Observations: []wire.AddressProbe{}},
		},
		Routes: []wire.AddressRoute{{Interface: "eth0", Destination: "0.0.0.0/0", Gateway: "10.0.0.1", Table: "main"}},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schema", "nodeId", "generation", "revision", "observedAt", "addresses", "routes"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("snapshot omitted required field %q", key)
		}
	}
	if decoded["revision"] != "42" || decoded["nodeId"] != nodeID.String() || decoded["generation"] != generation.String() {
		t.Fatalf("snapshot identity/revision changed: %s", raw)
	}
	addresses, ok := decoded["addresses"].([]any)
	if !ok || addresses == nil || len(addresses) != 3 {
		t.Fatalf("addresses must decode as a non-nil JSON array: %#v", decoded["addresses"])
	}
	container, ok := addresses[2].(map[string]any)
	if !ok {
		t.Fatalf("container address did not decode as an object: %#v", addresses[2])
	}
	observations, ok := container["observations"].([]any)
	if !ok || observations == nil || len(observations) != 0 {
		t.Fatalf("empty observations must decode as []: %#v", container["observations"])
	}
	routes, ok := decoded["routes"].([]any)
	if !ok || routes == nil || len(routes) != 1 {
		t.Fatalf("routes must decode as a non-nil JSON array: %#v", decoded["routes"])
	}
	if _, err := time.Parse(time.RFC3339, snapshot.ObservedAt); err != nil || !strings.HasSuffix(snapshot.ObservedAt, "Z") {
		t.Fatalf("observedAt is not RFC3339 UTC: %q", snapshot.ObservedAt)
	}
	assessment := wire.AssessAddress(snapshot.Addresses[0], "1.1.1.1")
	if assessment.State != "confirmed" || assessment.PublicIP != "1.1.1.1" {
		t.Fatalf("confirmed NAT assessment = %+v", assessment)
	}
	if got := wire.AssessAddress(snapshot.Addresses[1], "8.8.8.8"); got.State != "confirmed" || got.PublicIP != "8.8.8.8" {
		t.Fatalf("second NAT assessment = %+v", got)
	}
	internal := wire.AssessAddress(snapshot.Addresses[2], "")
	if internal.State != "excluded" || internal.Reason != "ineligible_source" {
		t.Fatalf("internal address was not excluded: %+v", internal)
	}
	conflict := snapshot.Addresses[0]
	conflict.Observations[1].PublicIP = "8.8.8.8"
	if got := wire.AssessAddress(conflict, "1.1.1.1"); got.State != "conflict" || got.Reason != "observer_mismatch" {
		t.Fatalf("observer conflict = %+v", got)
	}
}

type addressInventoryAgent struct {
	node     uuid.UUID
	server   *httptest.Server
	verified atomic.Bool
	queries  atomic.Int32
	legacy   bool
}

func (a *addressInventoryAgent) close() { a.server.Close() }

func newAddressInventoryAgent(t *testing.T, pki greR2PKI, snapshot wire.AddressSnapshot, legacy bool) *addressInventoryAgent {
	t.Helper()
	a := &addressInventoryAgent{node: uuid.MustParse(snapshot.NodeID), legacy: legacy}
	a.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			http.Error(w, "mTLS required", http.StatusUnauthorized)
			return
		}
		a.verified.Store(true)
		if r.URL.RawQuery != "" {
			a.queries.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if legacy || r.Method != http.MethodGet || r.URL.Path != wire.AddressInventoryPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snapshot)
	}))
	a.server.Config.ErrorLog = nil
	pair, err := tls.X509KeyPair([]byte(pki.agent.certPEM), []byte(pki.agent.keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(pki.ca.cert)
	a.server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	a.server.StartTLS()
	return a
}

func addressInventoryDatabaseAllowed(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") && net.ParseIP(u.Hostname()).IsLoopback() && u.Path == "/iceslab_address_inventory_test" && u.RawQuery == "" && u.Fragment == ""
}

// TestAddressInventoryMTLSRead exercises the real UserTransport method and the
// registered mTLS endpoint with two synthetic agents.
func TestAddressInventoryMTLSRead(t *testing.T) {
	dsn := os.Getenv("ICESLAB_ADDRESS_INVENTORY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a dedicated migrated ICESLAB_ADDRESS_INVENTORY_TEST_DATABASE_URL")
	}
	if !addressInventoryDatabaseAllowed(dsn) {
		t.Fatal("requires loopback iceslab_address_inventory_test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "db", "migrations")), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal("bootstrap address inventory stand: ", err)
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var empty bool
	if err := db.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM keygen_ca)`).Scan(&empty); err != nil || !empty {
		t.Fatal("address inventory database must be fresh")
	}
	pki := greR2NewPKI(t)
	readyID, legacyID := uuid.New(), uuid.New()
	readySnapshot := wire.AddressSnapshot{Schema: 1, NodeID: readyID.String(), Generation: uuid.NewString(), Revision: "7", ObservedAt: time.Now().UTC().Format(time.RFC3339), Addresses: []wire.AddressObservation{{ID: uuid.NewString(), Interface: "eth0", LocalIP: "10.0.0.2", PrefixLength: 24, Up: true, Kind: "host", Observations: []wire.AddressProbe{{Observer: "a", PublicIP: "1.1.1.1", Status: "ok"}, {Observer: "b", PublicIP: "1.1.1.1", Status: "ok"}}}, {ID: uuid.NewString(), Interface: "eth1", LocalIP: "10.0.1.2", PrefixLength: 24, Up: true, Kind: "host", Observations: []wire.AddressProbe{{Observer: "a", PublicIP: "8.8.8.8", Status: "ok"}, {Observer: "b", PublicIP: "8.8.8.8", Status: "ok"}}}, {ID: uuid.NewString(), Interface: "docker0", LocalIP: "172.18.0.1", PrefixLength: 16, Up: true, Kind: "container", Observations: []wire.AddressProbe{}}}, Routes: []wire.AddressRoute{}}
	legacySnapshot := readySnapshot
	legacySnapshot.NodeID = legacyID.String()
	ready := newAddressInventoryAgent(t, pki, readySnapshot, false)
	legacy := newAddressInventoryAgent(t, pki, legacySnapshot, true)
	t.Cleanup(ready.close)
	t.Cleanup(legacy.close)
	if _, err := db.Exec(ctx, `INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,$2,$3,$4)`, pki.ca.certPEM, pki.ca.keyPEM, pki.panel.certPEM, pki.panel.keyPEM); err != nil {
		t.Fatal(err)
	}
	for _, n := range []struct {
		id      uuid.UUID
		address string
	}{{readyID, ready.server.Listener.Addr().String()}, {legacyID, legacy.server.Listener.Addr().String()}} {
		if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,$3,'online',decode(repeat('01',32),'hex'),now())`, n.id, "address-"+n.id.String()[:8], n.address); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM nodes WHERE id=ANY($1::uuid[])`, []uuid.UUID{readyID, legacyID})
		_, _ = db.Exec(context.Background(), `DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1`, pki.ca.certPEM)
	})
	transport := fleet.NewUserTransport(fleet.NewNodes(db))
	t.Cleanup(transport.CloseIdleConnections)
	call := func(node uuid.UUID) (wire.AddressSnapshot, error) {
		return transport.ReadAddressInventory(ctx, node)
	}
	got, err := call(readyID)
	if err != nil || got.NodeID != readyID.String() || got.Revision != "7" || len(got.Addresses) != 3 || got.Addresses[2].Kind != "container" {
		t.Fatalf("ready inventory: err=%v snapshot=%+v", err, got)
	}
	if !ready.verified.Load() || ready.queries.Load() != 0 {
		t.Fatalf("mTLS/query contract violated: verified=%v queries=%d", ready.verified.Load(), ready.queries.Load())
	}
	if _, err := call(legacyID); !errors.Is(err, fleet.ErrAgentUnsupported) {
		t.Fatalf("legacy 404 = %v, want ErrAgentUnsupported", err)
	}
	if _, err := call(uuid.New()); !errors.Is(err, fleet.ErrAgentUnavailable) {
		t.Fatalf("unknown node = %v, want ErrAgentUnavailable", err)
	}
}
