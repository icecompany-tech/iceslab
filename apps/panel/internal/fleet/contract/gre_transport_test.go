package contract

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGRECommandUsesRegisteredMTLSIdentity(t *testing.T) {
	pki := newTransportTestPKI(t)
	for _, tc := range []struct {
		name              string
		command, response wire.GREPhase
		wrongNode         bool
	}{
		{"prepare", wire.GREPrepare, wire.GREPrepared, false},
		{"remove", wire.GRERemove, wire.GRERemoved, false},
		{"wrong node", wire.GREPrepare, wire.GREPrepared, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost || r.URL.Path != wire.GREControlPath {
					t.Error("GRE request lost its mTLS transport or route")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var cmd wire.GRECommand
				if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
					t.Error("invalid GRE request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				result := wire.GREACK{GREIdentity: cmd.GREIdentity, Phase: tc.response}
				if tc.response != wire.GRERemoved {
					expiry := time.Now().UTC().Add(time.Second)
					result.ExpiresAt = &expiry
				}
				if tc.wrongNode {
					result.NodeID = uuid.New()
				}
				if err := json.NewEncoder(w).Encode(result); err != nil {
					t.Error("write synthetic GRE ACK")
				}
			})
			transport, db := pki.transport(t, addr)
			cmd := wire.GRECommand{GREIdentity: wire.GREIdentity{
				LinkID: uuid.New(), Revision: "17", AttemptID: uuid.New(), NodeID: db.id,
				PeerNodeID: uuid.New(), Generation: uuid.New(), PeerGeneration: uuid.New(),
			}, Command: tc.command}
			ack, err := transport.SendGRECommand(t.Context(), db.id, cmd, time.Now().Add(10*time.Second))
			if tc.wrongNode {
				if !errors.Is(err, ErrAgentUnconfirmed) {
					t.Fatalf("foreign ACK accepted: %v", err)
				}
			} else if err != nil || ack.GREIdentity != cmd.GREIdentity || ack.Phase != tc.response {
				t.Fatalf("valid ACK refused: %v", err)
			}
		})
	}
}

func TestGREGenerationAndIntentRejectUntrustedTLS(t *testing.T) {
	pki := newTransportTestPKI(t)
	var requests atomic.Int32
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	tr, db := pki.transport(t, addr)
	original := db.target
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	other := newTransportTestPKI(t)
	for _, name := range []string{"foreign CA", "wrong SAN"} {
		t.Run(name, func(t *testing.T) {
			db.target = original
			if name == "foreign CA" {
				db.target.CertPem = other.ca.certPEM
			} else {
				db.target.Address = net.JoinHostPort("127.0.0.1", port)
			}
			if _, err := tr.ReadGREGeneration(t.Context(), db.id); !errors.Is(err, ErrAgentUnconfirmed) {
				t.Fatalf("generation accepted untrusted agent: %v", err)
			}
			intent := wire.GREAdmittedIntent{GREIdentity: wire.GREIdentity{NodeID: db.id}}
			if err := tr.AdmitGREIntent(t.Context(), db.id, intent, time.Now().Add(time.Second)); !errors.Is(err, ErrAgentUnconfirmed) {
				t.Fatalf("intent reached untrusted agent: %v", err)
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatal("request reached the untrusted TLS endpoint")
	}
}

func TestGREControlReplayAfterLostResponse(t *testing.T) {
	pki := newTransportTestPKI(t)
	var calls, transitions atomic.Int32
	var accepted wire.GRECommand
	expires := time.Now().UTC().Add(20 * time.Second)
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		var cmd wire.GRECommand
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
			t.Error("decode GRE replay")
			return
		}
		if calls.Add(1) == 1 {
			accepted = cmd
			transitions.Add(1)
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error("simulate lost HTTP response")
				return
			}
			_ = conn.Close()
			return
		}
		if cmd != accepted {
			t.Error("replayed command changed")
			w.WriteHeader(http.StatusConflict)
			return
		}
		if err := json.NewEncoder(w).Encode(wire.GREACK{GREIdentity: cmd.GREIdentity, Phase: wire.GREPrepared, ExpiresAt: &expires}); err != nil {
			t.Error("encode replayed proof")
		}
	})
	tr, db := pki.transport(t, addr)
	cmd := wire.GRECommand{GREIdentity: wire.GREIdentity{NodeID: db.id, LinkID: uuid.New(), AttemptID: uuid.New(), Revision: "17",
		PeerNodeID: uuid.New(), Generation: uuid.New(), PeerGeneration: uuid.New()}, Command: wire.GREPrepare}
	if _, err := tr.SendGRECommand(t.Context(), db.id, cmd, expires); !errors.Is(err, ErrAgentUnconfirmed) || errors.Is(err, ErrGREAgentRefused) {
		t.Fatalf("missing response was counted as ACK or refusal: %v", err)
	}
	for range 2 {
		ack, err := tr.SendGRECommand(t.Context(), db.id, cmd, expires)
		if err != nil || ack.ExpiresAt == nil || !ack.ExpiresAt.Equal(expires) {
			t.Fatalf("replay lost original proof expiry: %v", err)
		}
	}
	if calls.Load() != 3 || transitions.Load() != 1 {
		t.Fatal("replay changed agent state more than once")
	}
}

func TestGRETransportRecognizesAuthenticatedRefusal(t *testing.T) {
	pki := newTransportTestPKI(t)
	for _, tc := range []struct {
		name, path, code string
		status           int
		want             bool
	}{
		{"control refusal", wire.GREControlPath, "GRE_REFUSED", http.StatusConflict, true},
		{"proof refusal", wire.GREProofPath, "GRE_UNVERIFIED", http.StatusConflict, true},
		{"intent refusal", wire.GREIntentPath, "GRE_NOT_ADMITTED", http.StatusConflict, true},
		{"unknown conflict", wire.GREControlPath, "UNRELATED", http.StatusConflict, false},
		{"wrong status", wire.GREControlPath, "GRE_REFUSED", http.StatusServiceUnavailable, false},
		{"empty conflict", wire.GREControlPath, "", http.StatusConflict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.URL.Path != tc.path {
					t.Error("test did not reach the pinned GRE endpoint")
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(tc.status)
				if tc.code != "" {
					if err := json.NewEncoder(w).Encode(map[string]string{"error": tc.code, "message": "fixture"}); err != nil {
						t.Error("write test refusal")
					}
				}
			})
			tr, db := pki.transport(t, addr)
			id := wire.GREIdentity{NodeID: db.id}
			deadline := time.Now().Add(5 * time.Second)
			var err error
			switch tc.path {
			case wire.GREControlPath:
				_, err = tr.SendGRECommand(t.Context(), db.id, wire.GRECommand{GREIdentity: id, Command: wire.GREProbe}, deadline)
			case wire.GREIntentPath:
				err = tr.AdmitGREIntent(t.Context(), db.id, wire.GREAdmittedIntent{GREIdentity: id}, deadline)
			case wire.GREProofPath:
				err = tr.AdmitGREProof(t.Context(), db.id, wire.GREProofBundle{NodeID: id.NodeID, Generation: uuid.New()}, deadline)
			}
			if !errors.Is(err, ErrAgentUnconfirmed) || errors.Is(err, ErrGREAgentRefused) != tc.want {
				t.Fatalf("unexpected refusal classification: %v", err)
			}
		})
	}
}
