package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func TestGREPanelDrawingFixtureOverMTLS(t *testing.T) {
	for _, tc := range []struct {
		file, digest string
		terminal     bool
	}{
		{"gre-panel-entry.json", "44b8a619982dbeb00d13008a32de4554a4fcca60f81312f9cae612ea51ecbab5", false},
		{"gre-panel-exit.json", "ce6a63a8e4848ca3334c27d0b0530ef36affd477face0a136c3941cfedadee42", true},
	} {
		t.Run(tc.file, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("testdata", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(body)
			if hex.EncodeToString(digest[:]) != tc.digest {
				t.Fatal("PANEL fixture digest changed")
			}
			var drawing dto.ApplyInboundsRequest
			if err := json.Unmarshal(body, &drawing); err != nil || drawing.Chain == nil || len(drawing.Chain.GRETunnels) != 1 {
				t.Fatal("invalid PANEL fixture")
			}
			material := wire.ChainGRETunnel(drawing.Chain.GRETunnels[0])
			ca := greLoopbackMakeCert(t, nil, 0)
			agent := greLoopbackMakeCert(t, &ca, x509.ExtKeyUsageServerAuth)
			panel := greLoopbackMakeCert(t, &ca, x509.ExtKeyUsageClientAuth)
			pin := sha256.Sum256(panel.cert.Raw)
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			var engineChecks atomic.Int32
			manager := chain.New(chain.Config{BinaryPath: "/synthetic/sing-box", Logger: logger, Run: func(context.Context, string, ...string) ([]byte, error) {
				engineChecks.Add(1)
				return nil, errors.New("synthetic stop at engine boundary")
			}})
			node := uuid.New()
			s, err := New(Config{Logger: logger, Chain: manager, Payload: &payload.Payload{NodeID: node.String(), PanelClientFingerprint: hex.EncodeToString(pin[:])}})
			if err != nil {
				t.Fatal(err)
			}
			authority := NewGREProofAuthority()
			s.cfg.GRE = &GREStartup{Authority: authority}
			if err := s.installGREEndpoints(func(ctx context.Context, intent wire.GREAdmittedIntent, _ int, _ chain.GRESpec) (greAdmission, error) {
				if _, err := authority.Admit(ctx, intent); err != nil {
					return greAdmission{}, err
				}
				return greAdmission{coordinator: &greActiveCoordinatorFake{greControlFake: &greControlFake{generation: intent.Generation}, open: true},
					confirm: grePeerConfirmer(authority, intent.GREIdentity)}, nil
			}); err != nil {
				t.Fatal(err)
			}
			call := greProofNamespaceClient(t, t.Context(), s, ca, agent, panel)
			health := call(http.MethodGet, "/healthz", nil, http.StatusOK)
			if bytes.Contains(health, []byte(`"greApplyV1"`)) || bytes.Contains(health, []byte(`"greTunnelV1"`)) {
				t.Fatal("unverified fixture runtime advertised a GRE capability")
			}
			var boot wire.GREGeneration
			if err := json.Unmarshal(call(http.MethodGet, wire.GREGenerationPath, nil, http.StatusOK), &boot); err != nil || boot.NodeID != node {
				t.Fatal("invalid mTLS generation")
			}
			id := wire.GREIdentity{NodeID: node, Generation: boot.Generation, PeerNodeID: uuid.New(), PeerGeneration: uuid.New(),
				LinkID: uuid.MustParse(material.LinkID), Revision: material.Revision, AttemptID: uuid.New()}
			deadline := time.Now().UTC().Add(10 * time.Second)
			intent := wire.GREAdmittedIntent{GREIdentity: id, Material: material, ValidUntil: deadline}
			peer := wire.GREACK{GREIdentity: greOtherEnd(id), Phase: wire.GREActivated, ExpiresAt: &deadline}
			proof := wire.GREProofBundle{NodeID: node, Generation: boot.Generation, Intents: []wire.GREIntentProof{{Intent: intent}},
				Drawing: &wire.GREDrawingProof{SHA256: tc.digest, ValidUntil: deadline,
					Links: []wire.GREDrawingLinkProof{{Target: id, Peer: peer, Terminal: tc.terminal}}}}
			call(http.MethodPost, "/applyInbounds", body, http.StatusConflict)
			call(http.MethodPost, wire.GREProofPath, greSmokeJSON(t, proof), http.StatusNoContent)
			call(http.MethodPost, wire.GREIntentPath, greSmokeJSON(t, intent), http.StatusNoContent)
			call(http.MethodPost, "/applyInbounds", append(append([]byte{}, body...), '\n'), http.StatusConflict)
			if engineChecks.Load() != 0 {
				t.Fatal("missing or mismatched proof reached the engine")
			}
			call(http.MethodPost, "/applyInbounds", body, http.StatusConflict)
			if engineChecks.Load() != 1 {
				t.Fatal("exact PANEL wire and mTLS proof did not reach the engine check once")
			}
		})
	}
}
