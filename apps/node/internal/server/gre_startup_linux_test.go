package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

type greStartupAuthority struct {
	ack      wire.GREACK
	material wire.ChainGRETunnel
}

func (*greStartupAuthority) Admit(context.Context, wire.GREAdmittedIntent) (uint64, error) {
	return 0, nil
}

func (a *greStartupAuthority) PeerProof(_ context.Context, _ wire.GREIdentity, _ wire.GREPhase) (wire.GREACK, wire.ChainGRETunnel, error) {
	return a.ack, a.material, nil
}

func TestGREStartupRejectsUnconfirmedConfiguration(t *testing.T) {
	_, err := New(Config{Logger: slog.Default(), Payload: &payload.Payload{NodeID: uuid.NewString()}, GRE: &GREStartup{StateDir: t.TempDir()}})
	if !errors.Is(err, chain.ErrGREUnsupported) {
		t.Fatalf("startup accepted absent authority: %v", err)
	}
}

func TestGREStartupWiresGuardedGenerationEndpoint(t *testing.T) {
	tools := t.TempDir()
	for _, name := range []string{"nft", "ip", "ping"} {
		// Availability is checked at startup. The generation route runs no tool.
		if err := os.WriteFile(filepath.Join(tools, name), []byte("unexpected execution"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools)
	leaf := &x509.Certificate{Raw: []byte("synthetic panel certificate")}
	pin := sha256.Sum256(leaf.Raw)
	node := uuid.New()
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Logger: slog.Default(), Chain: chain.New(chain.Config{}),
		Payload: &payload.Payload{NodeID: node.String(), PanelClientFingerprint: hex.EncodeToString(pin[:])},
		GRE:     &GREStartup{StateDir: stateDir, Authority: &greStartupAuthority{}}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.routes()
	r := httptest.NewRequest(http.MethodGet, wire.GREGenerationPath, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("generation without TLS: %d", w.Code)
	}
	r.TLS = &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: [][]*x509.Certificate{{leaf}}}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var generation wire.GREGeneration
	if err := json.Unmarshal(w.Body.Bytes(), &generation); err != nil || w.Code != http.StatusOK || generation.NodeID != node || generation.Generation == uuid.Nil {
		t.Fatalf("invalid startup generation: status=%d value=%+v err=%v", w.Code, generation, err)
	}
}

func TestGREStartupRequiresMirroredAuthenticatedProof(t *testing.T) {
	local := wire.GREIdentity{NodeID: uuid.New(), PeerNodeID: uuid.New(), Generation: uuid.New(), PeerGeneration: uuid.New(),
		LinkID: uuid.New(), AttemptID: uuid.New(), Revision: "7"}
	peer := local
	peer.NodeID, peer.PeerNodeID = peer.PeerNodeID, peer.NodeID
	peer.Generation, peer.PeerGeneration = peer.PeerGeneration, peer.Generation
	expires := time.Now().Add(5 * time.Second)
	a := &greStartupAuthority{ack: wire.GREACK{GREIdentity: peer, Phase: wire.GREProbed, ExpiresAt: &expires}, material: wire.ChainGRETunnel{
		Iface: "gre-l3", LinkID: local.LinkID.String(), Revision: local.Revision, LocalOuter: "198.51.100.3", RemoteOuter: "198.51.100.2",
		LocalInnerCIDR: "172.23.197.2/32", RemoteInner: "172.23.197.1", MTU: 1400}}
	confirm := grePeerConfirmer(a, local)
	proof, err := confirm(t.Context(), chain.GREAttempt{Revision: 7}, chain.GREProbed)
	if err != nil || proof.LocalNode != peer.NodeID || proof.Generation != peer.Generation || proof.Revision != 7 {
		t.Fatalf("confirmed peer was not returned: %+v %v", proof, err)
	}
	a.ack.Generation = local.Generation
	if _, err := confirm(t.Context(), chain.GREAttempt{Revision: 7}, chain.GREProbed); !errors.Is(err, chain.ErrGREUnverified) {
		t.Fatalf("wrong generation granted GRE: %v", err)
	}
}
