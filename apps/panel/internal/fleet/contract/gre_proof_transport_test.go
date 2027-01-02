package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGRECapabilitiesPollCurrentAgentOverMTLS(t *testing.T) {
	pki := newTransportTestPKI(t)
	var renewal, multi atomic.Bool
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.URL.Path != "/healthz" || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = fmt.Fprintf(w, `{"status":"ok","greTunnelV1":true,"greApplyV1":true,"greRenewalV1":%t,"greMultiProtocolV1":%t,"chainEngine":"singbox","cores":[{"name":"singbox","engine":"singbox"}]}`, renewal.Load(), multi.Load())
	})
	transport, db := pki.transport(t, addr)
	for _, tc := range []struct{ renewal, multi bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		renewal.Store(tc.renewal)
		multi.Store(tc.multi)
		facts, err := transport.GRECascadeCapabilities(t.Context(), []uuid.UUID{db.id})
		f := facts[db.id]
		if err != nil || !f.GRETunnelV1 || !f.GREApplyV1 || f.GRERenewalV1 != tc.renewal || f.GREMultiProtocolV1 != (tc.renewal && tc.multi) {
			t.Fatalf("GRE facts did not reflect the current agent: renewal=%t multi=%t err=%v", f.GRERenewalV1, f.GREMultiProtocolV1, err)
		}
	}
}

func TestGREProofUsesRegisteredMTLSAndExactBundle(t *testing.T) {
	pki := newTransportTestPKI(t)
	var calls atomic.Int32
	want := make(chan wire.GREProofBundle, 1)
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost || r.URL.Path != wire.GREProofPath ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong GRE proof transport")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var got wire.GREProofBundle
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error("invalid GRE proof body")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		want <- got
		w.WriteHeader(http.StatusNoContent)
	})
	tr, db := pki.transport(t, addr)
	deadline := time.Now().UTC().Add(5 * time.Second)
	intent := wire.GREIdentity{NodeID: db.id, Generation: uuid.New(), PeerNodeID: uuid.New(),
		PeerGeneration: uuid.New(), AttemptID: uuid.New(), LinkID: uuid.New(), Revision: "7"}
	bundle := wire.GREProofBundle{NodeID: db.id, Generation: intent.Generation,
		Intents: []wire.GREIntentProof{{Intent: wire.GREAdmittedIntent{GREIdentity: intent, ValidUntil: deadline}}},
	}
	if err := tr.AdmitGREProof(t.Context(), db.id, bundle, deadline); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-want:
		if got.NodeID != bundle.NodeID || got.Generation != bundle.Generation || len(got.Intents) != 1 ||
			got.Intents[0].Intent.GREIdentity != intent || !got.Intents[0].Intent.ValidUntil.Equal(deadline) {
			t.Fatal("GRE proof transport changed intent")
		}
	default:
		t.Fatal("GRE proof did not reach registered node")
	}
	if err := tr.AdmitGREProof(t.Context(), uuid.New(), bundle, deadline); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatalf("foreign recipient accepted: %v", err)
	}
	db.target.CertPem = newTransportTestPKI(t).ca.certPEM
	if err := tr.AdmitGREProof(t.Context(), db.id, bundle, deadline); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatalf("untrusted agent received GRE proof: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("proof handler received %d requests", calls.Load())
	}
}
