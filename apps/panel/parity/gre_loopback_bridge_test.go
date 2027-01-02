package parity_test

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	sqlcgen "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGRELoopbackBridgePanelRemoveOnlyContract(t *testing.T) {
	ca := greR3CertFor(t, nil, 0)
	agent := greR3CertFor(t, &ca, x509.ExtKeyUsageServerAuth)
	panel := greR3CertFor(t, &ca, x509.ExtKeyUsageClientAuth)
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	pair, err := tls.X509KeyPair([]byte(agent.certPEM), []byte(agent.keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	panelPin := sha256.Sum256(panel.cert.Raw)

	nodeID := newUUID(t)
	peerID := newUUID(t)
	generation := newUUID(t)
	peerGeneration := newUUID(t)
	linkID := newUUID(t)
	var mu sync.Mutex
	var admitted *wire.GREAdmittedIntent
	var received []wire.GRECommand
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("bridge request did not use verified mTLS")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case wire.GREGenerationPath:
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			_ = json.NewEncoder(w).Encode(wire.GREGeneration{NodeID: nodeID, Generation: generation})
		case wire.GREIntentPath:
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			var intent wire.GREAdmittedIntent
			if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&intent) != nil || !intent.RemoveOnly || intent.NodeID != nodeID || intent.PeerNodeID != peerID || intent.Generation != generation || intent.PeerGeneration != peerGeneration {
				w.WriteHeader(http.StatusConflict)
				return
			}
			mu.Lock()
			if admitted != nil && (admitted.GREIdentity != intent.GREIdentity || admitted.Material != intent.Material || !admitted.RemoveOnly || intent.Revision < admitted.Revision) {
				mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				return
			}
			copyIntent := intent
			admitted = &copyIntent
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case wire.GREControlPath:
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			var command wire.GRECommand
			if json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&command) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			current := admitted
			if current != nil {
				copyIntent := *current
				current = &copyIntent
			}
			if current == nil || command.GREIdentity != current.GREIdentity || command.Command != wire.GRERemove {
				mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				return
			}
			received = append(received, command)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(wire.GREACK{GREIdentity: command.GREIdentity, Phase: wire.GRERemoved})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair},
		ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
				return errors.New("missing panel certificate")
			}
			got := sha256.Sum256(state.PeerCertificates[0].Raw)
			if got != panelPin {
				return errors.New("unexpected panel certificate")
			}
			return nil
		},
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	db := &greR3DB{id: nodeID, target: sqlcgen.UserTransportTargetRow{
		Address: net.JoinHostPort("localhost", port), CertPem: ca.certPEM,
		PanelClientCertPem: &panel.certPEM, PanelClientKeyPem: &panel.keyPEM,
	}}
	transport := fleet.NewUserTransport(fleet.NewNodes(db))
	t.Cleanup(transport.CloseIdleConnections)

	boot, err := transport.ReadGREGeneration(t.Context(), nodeID)
	if err != nil || boot.NodeID != nodeID || boot.Generation != generation {
		t.Fatalf("generation exchange failed: %v", err)
	}
	intent := wire.GREAdmittedIntent{
		GREIdentity: wire.GREIdentity{LinkID: linkID, Revision: "8", AttemptID: newUUID(t), NodeID: nodeID,
			PeerNodeID: peerID, Generation: generation, PeerGeneration: peerGeneration},
		Material: wire.ChainGRETunnel{LinkID: linkID.String(), Revision: "8", Iface: "gre-l3", LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3",
			LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", MTU: 1400},
		ValidUntil: time.Now().UTC().Add(10 * time.Second), RemoveOnly: true,
	}
	if err := transport.AdmitGREIntent(t.Context(), nodeID, intent, time.Now().Add(3*time.Second)); err != nil {
		t.Fatalf("remove-only intent was not admitted: %v", err)
	}
	for _, phase := range []wire.GREPhase{wire.GREPrepare, wire.GREProbe, wire.GREActivate} {
		if _, err := transport.SendGRECommand(t.Context(), nodeID, wire.GRECommand{GREIdentity: intent.GREIdentity, Command: phase}, time.Now().Add(3*time.Second)); !errors.Is(err, fleet.ErrAgentUnconfirmed) {
			t.Fatalf("remove-only phase %s was accepted: %v", phase, err)
		}
	}
	cleanup, err := transport.SendGRECommand(t.Context(), nodeID, wire.GRECommand{GREIdentity: intent.GREIdentity, Command: wire.GRERemove}, time.Now().Add(3*time.Second))
	if err != nil || cleanup.Phase != wire.GRERemoved || cleanup.ExpiresAt != nil {
		t.Fatalf("remove-only cleanup ACK invalid: %+v %v", cleanup, err)
	}

	extended := intent
	extended.ValidUntil = intent.ValidUntil.Add(10 * time.Second)
	if err := transport.AdmitGREIntent(t.Context(), nodeID, extended, time.Now().Add(3*time.Second)); err != nil {
		t.Fatalf("same cleanup identity could not refresh only its window: %v", err)
	}
	for name, changed := range map[string]wire.GREAdmittedIntent{
		"traffic mode": func() wire.GREAdmittedIntent { x := extended; x.RemoveOnly = false; return x }(),
		"material":     func() wire.GREAdmittedIntent { x := extended; x.Material.Iface = "gre-l4"; return x }(),
		"identity":     func() wire.GREAdmittedIntent { x := extended; x.AttemptID = newUUID(t); return x }(),
	} {
		t.Run(name, func(t *testing.T) {
			if err := transport.AdmitGREIntent(t.Context(), nodeID, changed, time.Now().Add(3*time.Second)); !errors.Is(err, fleet.ErrAgentUnconfirmed) {
				t.Fatalf("changed cleanup admission accepted: %v", err)
			}
		})
	}
	if len(received) != 1 {
		t.Fatalf("control calls=%d want=1", len(received))
	}
}

func newUUID(t *testing.T) uuid.UUID {
	t.Helper()
	return uuid.New()
}
