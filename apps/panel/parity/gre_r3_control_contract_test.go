package parity_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

type greR3DB struct {
	sqlcgen.DBTX
	id     uuid.UUID
	target sqlcgen.UserTransportTargetRow
}

func (db *greR3DB) QueryRow(ctx context.Context, _ string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return greR3Scan{err: err}
	}
	if len(args) != 1 || args[0] != db.id {
		return greR3Scan{err: pgx.ErrNoRows}
	}
	return greR3Scan{target: db.target}
}

type greR3Scan struct {
	target sqlcgen.UserTransportTargetRow
	err    error
}

const (
	greR3FaultNone int32 = iota
	greR3FaultMalformed
	greR3FaultLink
	greR3FaultAttempt
	greR3FaultPeer
	greR3FaultForeignPhase
)

func (s greR3Scan) Scan(dst ...any) error {
	if s.err != nil {
		return s.err
	}
	*dst[0].(*string) = s.target.Address
	*dst[1].(*string) = s.target.CertPem
	*dst[2].(**string) = s.target.PanelClientCertPem
	*dst[3].(**string) = s.target.PanelClientKeyPem
	return nil
}

type greR3Cert struct {
	cert    *x509.Certificate
	key     ed25519.PrivateKey
	certPEM string
	keyPEM  string
}

func greR3CertFor(t *testing.T, ca *greR3Cert, usage x509.ExtKeyUsage) greR3Cert {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
	}
	issuer, signer := tmpl, key
	if ca == nil {
		tmpl.IsCA = true
		tmpl.KeyUsage |= x509.KeyUsageCertSign
	} else {
		issuer, signer = ca.cert, ca.key
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		if usage == x509.ExtKeyUsageServerAuth {
			tmpl.DNSNames = []string{"localhost"}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, issuer, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return greR3Cert{
		cert:    cert,
		key:     key,
		certPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		keyPEM:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
	}
}

func TestGREP3PanelTransportSerializedControlContract(t *testing.T) {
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

	var received []wire.GRECommand
	var fault atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != wire.GREControlPath || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Errorf("control request lost method, path, or mTLS verification")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var command wire.GRECommand
		if err := json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&command); err != nil {
			t.Errorf("decode command: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received = append(received, command)
		phase := map[wire.GREPhase]wire.GREPhase{
			wire.GREPrepare:  wire.GREPrepared,
			wire.GREProbe:    wire.GREProbed,
			wire.GREActivate: wire.GREActivated,
			wire.GRERemove:   wire.GRERemoved,
		}[command.Command]
		ack := wire.GREACK{GREIdentity: command.GREIdentity, Phase: phase}
		if phase != wire.GRERemoved {
			expires := time.Now().UTC().Add(10 * time.Second)
			ack.ExpiresAt = &expires
		}
		switch fault.Swap(greR3FaultNone) {
		case greR3FaultMalformed:
			_, _ = w.Write([]byte(`{"phase":"prepared"}`))
			return
		case greR3FaultLink:
			ack.LinkID = uuid.New()
		case greR3FaultAttempt:
			ack.AttemptID = uuid.New()
		case greR3FaultPeer:
			ack.PeerNodeID = uuid.New()
		case greR3FaultForeignPhase:
			ack.Phase = wire.GREActivated
		}
		_ = json.NewEncoder(w).Encode(ack)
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

	nodeID := uuid.New()
	address := net.JoinHostPort("localhost", port)
	db := &greR3DB{id: nodeID, target: sqlcgen.UserTransportTargetRow{
		Address: address, CertPem: ca.certPEM, PanelClientCertPem: &panel.certPEM, PanelClientKeyPem: &panel.keyPEM,
	}}
	transport := fleet.NewUserTransport(fleet.NewNodes(db))
	t.Cleanup(transport.CloseIdleConnections)

	identity := wire.GREIdentity{LinkID: uuid.New(), Revision: "17", AttemptID: uuid.New(), NodeID: nodeID,
		PeerNodeID: uuid.New(), Generation: uuid.New(), PeerGeneration: uuid.New()}
	for _, tc := range []struct {
		command wire.GREPhase
		ack     wire.GREPhase
	}{
		{wire.GREPrepare, wire.GREPrepared}, {wire.GREProbe, wire.GREProbed},
		{wire.GREActivate, wire.GREActivated}, {wire.GRERemove, wire.GRERemoved},
	} {
		t.Run(string(tc.command), func(t *testing.T) {
			ack, err := transport.SendGRECommand(t.Context(), nodeID, wire.GRECommand{GREIdentity: identity, Command: tc.command}, time.Now().Add(5*time.Second))
			if err != nil || ack.Phase != tc.ack || ack.GREIdentity != identity {
				t.Fatalf("phase=%s ack=%s err=%v", tc.command, ack.Phase, err)
			}
			if tc.ack == wire.GRERemoved && ack.ExpiresAt != nil {
				t.Fatal("remove ACK renewed a lease")
			}
			if tc.ack != wire.GRERemoved && ack.ExpiresAt == nil {
				t.Fatal("non-remove ACK omitted its proof expiry")
			}
		})
	}

	t.Run("duplicate command is repeatable", func(t *testing.T) {
		duplicate, err := transport.SendGRECommand(t.Context(), nodeID, wire.GRECommand{GREIdentity: identity, Command: wire.GREPrepare}, time.Now().Add(5*time.Second))
		if err != nil || duplicate.Phase != wire.GREPrepared {
			t.Fatalf("duplicate command was not safely repeatable: %v", err)
		}
	})
	for _, tc := range []struct {
		name  string
		fault int32
	}{
		{"malformed ACK", greR3FaultMalformed}, {"wrong LinkID", greR3FaultLink},
		{"wrong AttemptID", greR3FaultAttempt}, {"wrong PeerNodeID", greR3FaultPeer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fault.Store(tc.fault)
			if _, err := transport.SendGRECommand(t.Context(), nodeID, wire.GRECommand{GREIdentity: identity, Command: wire.GREPrepare}, time.Now().Add(5*time.Second)); !errors.Is(err, fleet.ErrAgentUnconfirmed) {
				t.Fatalf("malformed or foreign ACK reached caller: %v", err)
			}
		})
	}
	t.Run("foreign phase reaches coordinator boundary", func(t *testing.T) {
		fault.Store(greR3FaultForeignPhase)
		foreign, err := transport.SendGRECommand(t.Context(), nodeID, wire.GRECommand{GREIdentity: identity, Command: wire.GREPrepare}, time.Now().Add(5*time.Second))
		if err != nil || foreign.Phase != wire.GREActivated {
			t.Fatalf("foreign phase was not delivered to the coordinator boundary: %v", err)
		}
	})
	t.Run("expired deadline is rejected before delivery", func(t *testing.T) {
		if _, err := transport.SendGRECommand(t.Context(), nodeID, wire.GRECommand{GREIdentity: identity, Command: wire.GREPrepare}, time.Now().Add(-time.Second)); err == nil {
			t.Fatal("expired transport deadline was accepted")
		}
	})
	if len(received) != 10 {
		t.Fatalf("request count=%d want=10", len(received))
	}
}
