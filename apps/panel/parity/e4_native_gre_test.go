package parity_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// The two mTLS peers synthesize measurements. No kernel action or external
// network is involved. The journal, endpoint lookup and RPCs are production.
func TestE4NativeGREJournalMTLS(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		pki := greR2NewPKI(t)
		f.exec(`INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,$2,$3,$4)`, pki.ca.certPEM, pki.ca.keyPEM, pki.panel.certPEM, pki.panel.keyPEM)
		entry := wire.NativeGREPairSide{NodeID: uuid.New(), Outer: netip.MustParseAddr("192.0.2.1")}
		exit := wire.NativeGREPairSide{NodeID: uuid.New(), Outer: netip.MustParseAddr("192.0.2.2")}
		source := netip.MustParsePrefix("10.51.0.9/32")
		snat := netip.MustParseAddr("198.51.100.2")
		now := time.Now().UTC()
		p := wire.NativeGREPlan{LinkID: uuid.New(), AttemptID: uuid.New(), PairID: uuid.New(), Revision: "1", Key: 700, MTU: 1400,
			Entry:    wire.NativeGREEnd{NativeGREPairSide: entry, Generation: uuid.New(), Inner: netip.MustParsePrefix("172.23.0.0/31")},
			Exit:     wire.NativeGREEnd{NativeGREPairSide: exit, Generation: uuid.New(), Inner: netip.MustParsePrefix("172.23.0.1/31")},
			IssuedAt: now, ValidUntil: now.Add(wire.NativeGRELifetime),
			Policies: []wire.NativeGREPolicy{{Source: source, SNAT: snat, EntryTable: 1001, ExitTable: 1002, EntryPriority: 2001, ExitPriority: 2002}},
		}
		pair := wire.NativeGREPair{Approved: true, ID: p.PairID, Entry: entry, Exit: exit}
		var entryCommits, exitCommits, entryRevokes, exitRevokes atomic.Int32
		var refuseExit atomic.Bool
		var observedOwners atomic.Int32
		for _, side := range []wire.NativeGRESide{wire.NativeGREEntry, wire.NativeGREExit} {
			end, commits, revokes := p.Entry, &entryCommits, &entryRevokes
			if side == wire.NativeGREExit {
				end, commits, revokes = p.Exit, &exitCommits, &exitRevokes
			}
			snapshot := fixtureGREInventory(end)
			if side == wire.NativeGREExit {
				snapshot = fixtureGREInventory(end, snat)
			}
			var inventory atomic.Pointer[wire.NativeGREInventory]
			inventory.Store(&snapshot)
			addr := nativeGREPeer(t, pki, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == wire.NativeGREInventoryPath {
					w.Header().Set("Content-Type", "application/json")
					reply := inventory.Load()
					if len(reply.Managed) != 0 {
						observedOwners.Add(1)
					}
					if err := json.NewEncoder(w).Encode(reply); err != nil {
						t.Error("encode inventory")
					}
					return
				}
				dec := json.NewDecoder(r.Body)
				var fence wire.NativeGREFence
				var err error
				switch r.URL.Path {
				case wire.NativeGREPreparePath:
					var req wire.NativeGREPrepareRequest
					err = dec.Decode(&req)
					fence = req.Fence
					digest, e := req.Plan.Digest()
					if e != nil || digest != fence.PlanSHA256 {
						t.Error("prepare digest mismatch")
						w.WriteHeader(400)
						return
					}
				case wire.NativeGREProbePath, wire.NativeGRERevokePath:
					err = dec.Decode(&fence)
				case wire.NativeGRECommitPath:
					var req wire.NativeGRECommitRequest
					err = dec.Decode(&req)
					fence = req.Fence
					if side == wire.NativeGREEntry && (req.ExitCommitted == nil || req.ExitCommitted.NodeID != exit.NodeID || exitCommits.Load() == 0) {
						t.Error("entry opened before exit")
						w.WriteHeader(409)
						return
					}
				default:
					t.Error("unexpected native path")
					w.WriteHeader(404)
					return
				}
				if err != nil || fence.NodeID != end.NodeID || fence.Generation != end.Generation || fence.Side != side {
					t.Error("wrong registered peer")
					w.WriteHeader(403)
					return
				}
				var result any = fence
				switch r.URL.Path {
				case wire.NativeGREPreparePath:
					inventory.Store(greFixtureTransition(*inventory.Load(), p, fence, wire.NativeGREPreparePath))
				case wire.NativeGREProbePath:
					result = wire.NativeGREACK{NodeID: end.NodeID, Generation: end.Generation, PlanSHA256: fence.PlanSHA256, Revision: fence.Revision, ObservedAt: time.Now().UTC(), OuterMTU: 1500, KernelGRE: true, PeerRoute: true, ReturnPath: true, PMTUAndMSS: true, Protocol47: true, Egress: []wire.NativeGREEgressACK{{Source: source, SNAT: snat, TCP: true, UDP: true, ICMP: true}}}
				case wire.NativeGRECommitPath:
					inventory.Store(greFixtureTransition(*inventory.Load(), p, fence, wire.NativeGRECommitPath))
					commits.Add(1)
				case wire.NativeGRERevokePath:
					revokes.Add(1)
					if side == wire.NativeGREExit && refuseExit.Load() {
						w.WriteHeader(503)
						return
					}
					inventory.Store(greFixtureTransition(*inventory.Load(), p, fence, wire.NativeGRERevokePath))
				}
				if err := json.NewEncoder(w).Encode(result); err != nil {
					t.Error(err)
				}
			})
			f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,$3,'online',decode(repeat('01',32),'hex'),now())`, end.NodeID, "fixture-native-"+string(side), addr)
		}
		agents := fleet.NewUserTransport(fleet.NewNodes(f.pool))
		defer agents.CloseIdleConnections()
		store := nativegre.NewPostgresStore(f.pool)
		transport := fleet.NativeGRETransport{Agents: agents}
		var window nativegre.InventoryWindow
		c := nativegre.New(store, transport, func(ctx context.Context, candidate wire.NativeGREPlan) (nativegre.Admission, error) {
			return window.Inspect(ctx, transport, pair, candidate, time.Now)
		}, time.Now)
		for range 2 {
			if got, err := c.Apply(f.ctx, p); err != nil || got.Revision != "1" {
				t.Fatalf("apply/replay: %v", err)
			}
		}
		if observedOwners.Load() < 4 {
			t.Fatal("missing registered resource reports after prepare")
		}
		if entryCommits.Load() != 1 || exitCommits.Load() != 1 {
			t.Fatal("replay repeated effects")
		}
		refuseExit.Store(true)
		if err := c.Revoke(f.ctx, p.LinkID, p.Revision); err == nil {
			t.Fatal("incomplete withdrawal accepted")
		}
		refuseExit.Store(false)
		restarted := nativegre.NewPostgresStore(f.pool)
		if err := restarted.RecoverLink(f.ctx, p.LinkID, time.Now); err != nil {
			t.Fatal(err)
		}
		if err := restarted.RecoverLink(f.ctx, p.LinkID, time.Now); err != nil {
			t.Fatal(err)
		}
		if entryRevokes.Load() != 1 || exitRevokes.Load() != 2 {
			t.Fatalf("expected retry only at failed peer: %d %d", entryRevokes.Load(), exitRevokes.Load())
		}
		if _, err := c.Apply(f.ctx, p); err == nil || entryCommits.Load() != 1 || exitCommits.Load() != 1 {
			t.Fatal("withdrawn revision reopened")
		}
	})
}

func fixtureGREInventory(end wire.NativeGREEnd, snat ...netip.Addr) wire.NativeGREInventory {
	return wire.NativeGREInventory{Schema: wire.NativeGREInventorySchema, NodeID: end.NodeID, Generation: end.Generation, Revision: "1", ObservedAt: time.Now().UTC(), NativeGREv1: true,
		Resources: wire.NativeGRELocalResources{NodeID: end.NodeID, Tunnels: []wire.NativeGRETunnelClaim{}, Routes: []netip.Prefix{}, Addresses: []netip.Addr{end.Outer}, SNAT: []netip.Addr{}, AssignedSNAT: append([]netip.Addr{}, snat...), Tables: []uint32{}, Priorities: []uint32{}}}
}

func nativeGREPeer(t *testing.T, pki greR2PKI, handle http.HandlerFunc) string {
	t.Helper()
	cert, err := tls.X509KeyPair([]byte(pki.agent.certPEM), []byte(pki.agent.keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(pki.ca.cert)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := http.MethodPost
		if r.URL.Path == wire.NativeGREInventoryPath {
			method = http.MethodGet
		}
		if r.Method != method || r.URL.RawQuery != "" || r.URL.ForceQuery || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || !r.TLS.PeerCertificates[0].Equal(pki.panel.cert) {
			t.Error("invalid coordinator identity")
			w.WriteHeader(403)
			return
		}
		handle(w, r)
	}))
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}
