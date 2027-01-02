package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

func TestGREProofRouteRequiresPinnedPanelAndHandlesMultipleLinks(t *testing.T) {
	node := uuid.New()
	cert := &x509.Certificate{Raw: []byte("synthetic pinned panel certificate")}
	pin := sha256.Sum256(cert.Raw)
	verified := &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
	a := NewGREProofAuthority().(*greProofAuthority)
	now := time.Now().UTC()
	a.clock = func() time.Time { return now }
	s, err := New(Config{Logger: slog.Default(), Payload: &payload.Payload{NodeID: node.String(), PanelClientFingerprint: hex.EncodeToString(pin[:])}})
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.GRE = &GREStartup{Authority: a}
	if err := s.installGREEndpointsWithClock(func(context.Context, wire.GREAdmittedIntent, int, chain.GRESpec) (greAdmission, error) {
		return greAdmission{}, chain.ErrGREUnsupported
	}, a.clock); err != nil {
		t.Fatal(err)
	}
	first := wire.GREIdentity{LinkID: uuid.New(), Revision: "7", AttemptID: uuid.New(), NodeID: node, PeerNodeID: uuid.New(),
		Generation: a.boot.Generation, PeerGeneration: uuid.New()}
	second := first
	second.LinkID, second.AttemptID, second.PeerNodeID, second.PeerGeneration = uuid.New(), uuid.New(), uuid.New(), uuid.New()
	makeIntent := func(id wire.GREIdentity, iface, local, remote string) wire.GREAdmittedIntent {
		return wire.GREAdmittedIntent{GREIdentity: id, ValidUntil: now.Add(25 * time.Second), Material: wire.ChainGRETunnel{
			LinkID: id.LinkID.String(), Revision: id.Revision, Iface: iface, LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3",
			LocalInnerCIDR: local + "/32", RemoteInner: remote, MTU: 1400}}
	}
	one := makeIntent(first, "gre-l3", "172.23.197.1", "172.23.197.2")
	two := makeIntent(second, "gre-l4", "172.23.197.5", "172.23.197.6")
	two.Material.RemoteOuter = "198.51.100.4"
	makePeer := func(intent wire.GREAdmittedIntent, local string, phase wire.GREPhase) wire.GREPeerProof {
		m := intent.Material
		m.LocalOuter, m.RemoteOuter = m.RemoteOuter, m.LocalOuter
		m.LocalInnerCIDR, m.RemoteInner = m.RemoteInner+"/32", local
		return wire.GREPeerProof{Target: intent.GREIdentity, Material: m, ACK: wire.GREACK{
			GREIdentity: greOtherEnd(intent.GREIdentity), Phase: phase, ExpiresAt: &intent.ValidUntil}}
	}
	prepared := makePeer(one, "172.23.197.1", wire.GREPrepared)
	probed := makePeer(two, "172.23.197.5", wire.GREProbed)
	digest := sha256.Sum256([]byte("synthetic drawing"))
	drawing := wire.GREDrawingProof{SHA256: hex.EncodeToString(digest[:]), ValidUntil: now.Add(20 * time.Second), Links: []wire.GREDrawingLinkProof{
		{Target: first, Peer: makePeer(one, "172.23.197.1", wire.GREActivated).ACK},
		{Target: second, Peer: makePeer(two, "172.23.197.5", wire.GREActivated).ACK},
	}}
	bundle := wire.GREProofBundle{NodeID: node, Generation: first.Generation, Intents: []wire.GREIntentProof{{Intent: one}, {Intent: two}},
		Peers: []wire.GREPeerProof{prepared, probed}, Drawing: &drawing}
	call := func(method string, value wire.GREProofBundle, state *tls.ConnectionState, want int) {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, wire.GREProofPath, bytes.NewReader(body))
		req.TLS = state
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("proof HTTP %d, want %d: %s", w.Code, want, w.Body.String())
		}
	}
	call(http.MethodPost, bundle, nil, http.StatusUnauthorized)
	call(http.MethodPatch, bundle, verified, http.StatusMethodNotAllowed)
	wrong := bundle
	wrong.Generation = uuid.New()
	call(http.MethodPost, wrong, verified, http.StatusConflict)
	wrong = bundle
	wrong.Peers = []wire.GREPeerProof{prepared, probed}
	wrong.Peers[1].Material.Iface = "gre-l3"
	call(http.MethodPost, wrong, verified, http.StatusConflict)
	if _, err := a.Admit(t.Context(), one); err == nil {
		t.Fatal("partial bundle was admitted")
	}
	call(http.MethodPost, bundle, verified, http.StatusNoContent)
	call(http.MethodPost, bundle, verified, http.StatusNoContent)
	for _, p := range bundle.Peers {
		if ack, _, err := a.PeerProof(t.Context(), p.ACK.GREIdentity, p.ACK.Phase); err != nil || ack.GREIdentity != p.ACK.GREIdentity {
			t.Fatalf("peer ACK not found: %v", err)
		}
	}
	if got, err := a.AuthorizeDrawing(t.Context(), digest); err != nil || len(got.Links) != 2 {
		t.Fatalf("multi-link proof: %v", err)
	}
	patched := one
	patched.Material.MTU++
	update := wire.GREProofBundle{NodeID: node, Generation: a.boot.Generation, Intents: []wire.GREIntentProof{{Intent: patched}}}
	call(http.MethodPost, update, verified, http.StatusConflict)
	patched.Revision, patched.Material.Revision, patched.AttemptID = "8", "8", uuid.New()
	update.Intents[0].Intent = patched
	call(http.MethodPost, update, verified, http.StatusNoContent)
	if _, err := a.AuthorizeDrawing(t.Context(), digest); err == nil {
		t.Fatal("drawing survived revision change")
	}
	if _, _, err := a.PeerProof(t.Context(), prepared.ACK.GREIdentity, wire.GREPrepared); err == nil {
		t.Fatal("previous peer proof survived PATCH")
	}
	remove := patched
	remove.Revision, remove.Material.Revision, remove.RemoveOnly = "9", "9", true
	update.Intents[0] = wire.GREIntentProof{Intent: remove, Withdraws: "8"}
	call(http.MethodPost, update, verified, http.StatusNoContent)
	now = now.Add(31 * time.Second)
	call(http.MethodPost, update, verified, http.StatusConflict)
	remove.ValidUntil = now.Add(25 * time.Second)
	update.Intents[0].Intent = remove
	call(http.MethodPost, update, verified, http.StatusNoContent)
	if rev, err := a.Admit(t.Context(), remove); err != nil || rev != 8 {
		t.Fatalf("remove retry: %d %v", rev, err)
	}
	update.Intents[0].Intent.RemoveOnly = false
	update.Intents[0].Withdraws = ""
	call(http.MethodPost, update, verified, http.StatusConflict)
}
