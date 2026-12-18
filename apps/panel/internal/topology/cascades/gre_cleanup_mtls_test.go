package cascades

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type greRemovalPeer struct {
	mu                                  sync.Mutex
	node, generation                    uuid.UUID
	intent                              wire.GREAdmittedIntent
	proof                               *wire.GREIntentProof
	offline, loseACK                    bool
	removed                             bool
	removals, rejected, trafficCommands int
	lastWithdrawn                       uint64
	removeRevisions                     []uint64
}

func (p *greRemovalPeer) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if p.offline {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	now := time.Now().UTC()
	switch r.URL.Path {
	case wire.GREGenerationPath:
		writeGRETestJSON(w, wire.GREGeneration{NodeID: p.node, Generation: p.generation})
	case wire.GREProofPath:
		var proof wire.GREProofBundle
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&proof) != nil ||
			proof.NodeID != p.node || proof.Generation != p.generation ||
			len(proof.Intents) != 1 || len(proof.Peers) != 0 || proof.Drawing != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		grant := proof.Intents[0]
		i := grant.Intent
		rev, revErr := strconv.ParseUint(i.Revision, 10, 64)
		withdraws, priorErr := strconv.ParseUint(grant.Withdraws, 10, 64)
		if i.NodeID != p.node || i.Generation != p.generation || !i.RemoveOnly ||
			!now.Before(i.ValidUntil) || i.ValidUntil.After(now.Add(wire.GREProofLifetime)) ||
			revErr != nil || priorErr != nil || withdraws == 0 || withdraws >= rev {
			w.WriteHeader(http.StatusConflict)
			return
		}
		p.proof = &grant
		w.WriteHeader(http.StatusNoContent)
	case wire.GREIntentPath:
		var i wire.GREAdmittedIntent
		if json.NewDecoder(r.Body).Decode(&i) != nil ||
			i.NodeID != p.node || i.Generation != p.generation ||
			!now.Before(i.ValidUntil) || i.ValidUntil.After(now.Add(wire.GREProofLifetime)) {
			p.rejected++
			w.WriteHeader(http.StatusConflict)
			return
		}
		if !i.RemoveOnly {
			p.trafficCommands++
			w.WriteHeader(http.StatusConflict)
			return
		}
		if p.proof == nil || p.proof.Intent.GREIdentity != i.GREIdentity ||
			p.proof.Intent.Material != i.Material || !p.proof.Intent.ValidUntil.Equal(i.ValidUntil) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		revision, err := strconv.ParseUint(i.Revision, 10, 64)
		previousRevision, _ := strconv.ParseUint(p.intent.Revision, 10, 64)
		if err != nil || revision == 0 || revision < previousRevision || revision < p.lastWithdrawn {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if revision == previousRevision {
			// NODE only permits changing ValidUntil on the same removal revision.
			renewal := p.intent
			renewal.ValidUntil = i.ValidUntil
			if renewal != i {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if !i.ValidUntil.After(p.intent.ValidUntil) {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		p.intent = i
		w.WriteHeader(http.StatusNoContent)
	case wire.GREControlPath:
		var c wire.GRECommand
		if json.NewDecoder(r.Body).Decode(&c) != nil || c.GREIdentity != p.intent.GREIdentity || !now.Before(p.intent.ValidUntil) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if c.Command != wire.GRERemove || !p.intent.RemoveOnly {
			p.trafficCommands++
			w.WriteHeader(http.StatusConflict)
			return
		}
		revision, err := strconv.ParseUint(c.Revision, 10, 64)
		if err != nil || revision == 0 || revision < p.lastWithdrawn {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if revision > p.lastWithdrawn {
			p.lastWithdrawn = revision
			p.removeRevisions = append(p.removeRevisions, revision)
		}
		if !p.removed {
			p.removals++
			p.removed = true
		}
		if p.loseACK {
			p.loseACK = false
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeGRETestJSON(w, wire.GREACK{GREIdentity: c.GREIdentity, Phase: wire.GRERemoved})
	default:
		http.NotFound(w, r)
	}
}

func writeGRETestJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

type greFixtureCert struct {
	cert            *x509.Certificate
	key             ed25519.PrivateKey
	certPEM, keyPEM []byte
}

func mintGREFixtureCert(t *testing.T, issuer *greFixtureCert, usage x509.ExtKeyUsage) greFixtureCert {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: serial, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature}
	parent, signer := cert, key
	if issuer == nil {
		cert.IsCA = true
		cert.KeyUsage |= x509.KeyUsageCertSign
	} else {
		parent, signer = issuer.cert, issuer.key
		cert.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		if usage == x509.ExtKeyUsageServerAuth {
			cert.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, parent, public, signer)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return greFixtureCert{leaf, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})}
}

func (p *greRemovalPeer) start(t *testing.T, root *greFixtureCert) string {
	t.Helper()
	leaf := mintGREFixtureCert(t, root, x509.ExtKeyUsageServerAuth)
	cert, err := tls.X509KeyPair(leaf.certPEM, leaf.keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(root.cert)
	server := httptest.NewUnstartedServer(http.HandlerFunc(p.serve))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

func checkGREExpiredCleanupMTLS(t *testing.T, w *Writer, allocation GREAllocation) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	old := now.Add(-2 * time.Minute)
	left := &greRemovalPeer{node: allocation.From, generation: uuid.New()}
	right := &greRemovalPeer{node: allocation.To, generation: uuid.New(), offline: true}
	ca := mintGREFixtureCert(t, nil, 0)
	client := mintGREFixtureCert(t, &ca, x509.ExtKeyUsageClientAuth)
	if _, err := w.db.Exec(ctx, "CREATE TABLE nodes (id uuid PRIMARY KEY, address text NOT NULL, status text NOT NULL DEFAULT 'online', deleted_at timestamptz); CREATE TABLE keygen_ca(id integer PRIMARY KEY, cert_pem text, panel_client_cert_pem text, panel_client_key_pem text)"); err != nil {
		t.Fatal("create synthetic transport tables: ", err)
	}
	if _, err := w.db.Exec(ctx, "INSERT INTO keygen_ca VALUES (1,$1,$2,$3)", string(ca.certPEM), string(client.certPEM), string(client.keyPEM)); err != nil {
		t.Fatal("seed synthetic mTLS trust")
	}
	for _, peer := range []*greRemovalPeer{left, right} {
		if _, err := w.db.Exec(ctx, "INSERT INTO nodes(id,address) VALUES ($1,$2)", peer.node, peer.start(t, &ca)); err != nil {
			t.Fatal("seed synthetic registered node: ", err)
		}
	}
	tr := fleet.NewUserTransport(fleet.NewNodes(w.db))
	t.Cleanup(tr.CloseIdleConnections)
	gens := GREGenerations{From: left.generation, To: right.generation}
	attempt := uuid.New()
	started, err := w.StartGREAttempt(ctx, allocation.LinkID, attempt, allocation.Revision, gens, old)
	if err != nil || len(started.Commands) != 2 {
		t.Fatalf("start expired test attempt: %v", err)
	}
	if err := tr.AdmitGREIntent(ctx, left.node, started.Commands[0].Intent, now.Add(time.Second)); !errors.Is(err, fleet.ErrAgentUnconfirmed) {
		t.Fatalf("mTLS agent did not reject expired traffic intent: %v", err)
	}
	// Persist an earlier cleanup window that has also expired.
	cleanup, err := w.ResumeGREAttempt(ctx, allocation.LinkID, gens, old.Add(wire.GREProofLifetime))
	if err != nil || len(cleanup.Commands) != 2 || !cleanup.Commands[0].Intent.RemoveOnly || now.Before(cleanup.Commands[0].Intent.ValidUntil) {
		t.Fatalf("create old cleanup window: %v", err)
	}
	priorRemove := cleanup.Commands[0].Intent
	if err := tr.AdmitGREIntent(ctx, left.node, priorRemove, now.Add(time.Second)); !errors.Is(err, fleet.ErrAgentUnconfirmed) {
		t.Fatalf("mTLS agent did not reject expired remove-only intent: %v", err)
	}
	restarted := NewWriter(w.db, WriterDependencies{})
	progress, err := restarted.RunGRELink(ctx, tr, allocation.LinkID)
	if err == nil || progress.Ready || progress.Phase != wire.GRERemove || len(progress.Commands) != 1 || progress.Commands[0].NodeID != right.node {
		t.Fatalf("available end not withdrawn independently: %+v %v", progress, err)
	}
	left.mu.Lock()
	previousACK := wire.GREACK{GREIdentity: left.intent.GREIdentity, Phase: wire.GRERemoved}
	firstRemovalRevision := left.lastWithdrawn
	left.mu.Unlock()
	right.mu.Lock()
	right.offline, right.loseACK, right.generation = false, true, uuid.New()
	right.mu.Unlock()
	pending, err := restarted.RunGRELink(ctx, tr, allocation.LinkID)
	if err == nil || pending.Ready || pending.Phase != wire.GRERemove || len(pending.Commands) != 1 ||
		pending.Commands[0].NodeID != right.node || pending.Commands[0].Generation != right.generation {
		t.Fatalf("generation change did not re-ack the unchanged end: phase=%s pending=%d err=%v",
			pending.Phase, len(pending.Commands), err)
	}
	newRevision, err := strconv.ParseUint(pending.Commands[0].Revision, 10, 64)
	if err != nil || newRevision != firstRemovalRevision+1 {
		t.Fatal("generation change did not issue the next removal revision")
	}
	// A new writer must recover the same removal fence and the one missing ACK.
	restarted = NewWriter(w.db, WriterDependencies{})
	gens.To = right.generation
	resumed, err := restarted.ResumeGREAttempt(ctx, allocation.LinkID, gens, time.Now().UTC())
	if err != nil || resumed.Ready || resumed.Phase != wire.GRERemove ||
		len(resumed.Commands) != 1 || resumed.Commands[0] != pending.Commands[0] {
		t.Fatalf("removal revision and ACK did not survive panel restart: %v", err)
	}
	row, err := sqlcgen.New(w.db).FindGREAllocation(ctx, allocation.LinkID)
	if err != nil || !row.Withdrawn || uint64(row.Revision) != newRevision {
		t.Fatalf("allocation did not persist the new withdrawal fence: %v", err)
	}
	if _, err := restarted.AcceptGREACK(ctx, left.node, previousACK, time.Now().UTC()); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("stale removal ACK was accepted: %v", err)
	}
	// Advance only the stored cleanup clock, simulating another 30s+ outage.
	// The traffic lease in the same persisted attempt must remain intact.
	if _, err := restarted.editGREAttempt(ctx, allocation.LinkID, old, func(_ context.Context, _ *sqlcgen.Queries, _ GREAllocation, s *greAttemptState) error {
		if !s.IntentUntil.Equal(started.Commands[0].Intent.ValidUntil) ||
			!s.Deadline.Equal(started.Commands[0].Deadline) {
			return errors.New("generation change extended or changed traffic expiry")
		}
		s.RemoveUntil = old.Add(time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	right.mu.Lock()
	// Simulate the agent observing expiry of this same admission window.
	right.intent.ValidUntil = old.Add(time.Minute)
	right.mu.Unlock()
	finished, err := restarted.RunGRELink(ctx, tr, allocation.LinkID)
	if err != nil || finished.Ready || finished.Phase != wire.GRERemoved {
		t.Fatalf("cleanup did not resume after lost ACK and expiry: %+v %v", finished, err)
	}
	left.mu.Lock()
	defer left.mu.Unlock()
	right.mu.Lock()
	defer right.mu.Unlock()
	if left.removals != 1 || right.removals != 1 || left.rejected != 2 ||
		left.trafficCommands != 0 || right.trafficCommands != 0 ||
		right.intent.Generation != right.generation || left.intent.PeerGeneration != right.generation ||
		len(left.removeRevisions) != 2 || len(right.removeRevisions) != 1 ||
		left.lastWithdrawn != newRevision || right.lastWithdrawn != newRevision {
		t.Fatal("cleanup did not converge at both ends without duplicate mutation or traffic")
	}
}
