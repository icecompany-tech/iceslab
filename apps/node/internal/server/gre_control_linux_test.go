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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

type greControlFake struct {
	generation uuid.UUID
	phase      chain.GREPhase
	revision   uint64
	deadline   time.Time
	removed    bool
}

func (f *greControlFake) Generation() uuid.UUID { return f.generation }
func (f *greControlFake) Prepare(_ context.Context, a chain.GREAttempt) error {
	if a.Revision < f.revision || f.removed && a.Revision == f.revision {
		return chain.ErrGREStale
	}
	f.phase, f.revision, f.deadline = chain.GREPrepared, a.Revision, a.ValidUntil
	return nil
}
func (f *greControlFake) proof(p chain.GREPhase) (chain.GREProof, error) {
	if f.phase != p {
		return chain.GREProof{}, chain.ErrGREUnverified
	}
	return chain.GREProof{Phase: p, ExpiresAt: f.deadline}, nil
}
func (f *greControlFake) Prepared(uuid.UUID, uint64) (chain.GREProof, error) {
	return f.proof(chain.GREPrepared)
}
func (f *greControlFake) Probed(uuid.UUID, uint64) (chain.GREProof, error) {
	return f.proof(chain.GREProbed)
}
func (f *greControlFake) Activated(uuid.UUID, uint64) (chain.GREProof, error) {
	return f.proof(chain.GREActivated)
}
func (f *greControlFake) Probe(ctx context.Context, _ uuid.UUID, _ uint64, confirm chain.GREPeerConfirm) (chain.GREProof, error) {
	if _, err := f.proof(chain.GREPrepared); err != nil {
		return chain.GREProof{}, err
	}
	if _, err := confirm(ctx, chain.GREAttempt{}, chain.GREPrepared); err != nil {
		return chain.GREProof{}, err
	}
	f.phase = chain.GREProbed
	return f.proof(chain.GREProbed)
}
func (f *greControlFake) Activate(ctx context.Context, _ chain.GREProof, confirm chain.GREPeerConfirm) error {
	if _, err := confirm(ctx, chain.GREAttempt{}, chain.GREProbed); err != nil {
		return err
	}
	f.phase = chain.GREActivated
	return nil
}
func (f *greControlFake) Withdraw(_ context.Context, _ uuid.UUID, revision uint64) error {
	if revision < f.revision || revision == f.revision && !f.removed {
		return chain.ErrGREStale
	}
	f.phase, f.revision, f.removed = "", revision, true
	return nil
}

func TestGREControlRequiresPinnedTLSIdentityAndAdmission(t *testing.T) {
	cert := &x509.Certificate{Raw: []byte("synthetic panel leaf")}
	state := &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
	pin := sha256.Sum256(cert.Raw)
	local, peer, link, attempt, peerGen := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	fake := &greControlFake{generation: uuid.New()}
	intent := chain.GREAttempt{ID: attempt, LocalNode: local, PeerNode: peer, PeerGeneration: peerGen,
		Revision: 7, Spec: chain.GRESpec{LinkID: link}, ValidUntil: time.Now().Add(20 * time.Second)}
	s, err := New(Config{Logger: slog.Default(), Payload: &payload.Payload{NodeID: local.String(), PanelClientFingerprint: hex.EncodeToString(pin[:])}})
	if err != nil {
		t.Fatal(err)
	}
	body := func(phase string) string {
		t.Helper()
		x, err := json.Marshal(map[string]string{"command": phase, "linkId": link.String(), "revision": strconv.FormatUint(intent.Revision, 10),
			"attemptId": attempt.String(), "nodeId": local.String(), "peerNodeId": peer.String(), "generation": fake.generation.String(), "peerGeneration": peerGen.String()})
		if err != nil {
			t.Fatal(err)
		}
		return string(x)
	}
	call := func(body string, ts *tls.ConnectionState, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/gre/control", strings.NewReader(body))
		r.TLS = ts
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status=%d want=%d body=%s", w.Code, want, w.Body.String())
		}
		return w
	}
	call(body("prepare"), state, http.StatusNotFound)
	reads := 0
	var confirmErr error
	s.greControl = s.greControlHandler(func(context.Context, greControlCommand) (greControlLink, error) {
		reads++
		return greControlLink{coordinator: fake, intent: intent, removeOnly: intent.Revision > 7, confirm: func(_ context.Context, _ chain.GREAttempt, p chain.GREPhase) (chain.GREProof, error) {
			return chain.GREProof{Phase: p}, confirmErr
		}}, nil
	})
	call(body("prepare"), nil, http.StatusUnauthorized)
	wrongLeaf := &x509.Certificate{Raw: []byte("synthetic wrong leaf")}
	wrongState := &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{wrongLeaf}, VerifiedChains: [][]*x509.Certificate{{wrongLeaf}}}
	call(body("prepare"), wrongState, http.StatusUnauthorized)
	call(strings.Replace(body("prepare"), local.String(), uuid.New().String(), 1), state, http.StatusForbidden)
	call(strings.Replace(body("prepare"), `"revision":"7"`, `"revision":"07"`, 1), state, http.StatusBadRequest)
	call(`{"revision":"7",`+body("prepare")[1:], state, http.StatusBadRequest)
	if reads != 0 || fake.phase != "" {
		t.Fatal("rejected input reached admission or coordinator")
	}
	call(strings.Replace(body("prepare"), peerGen.String(), uuid.New().String(), 1), state, http.StatusConflict)
	stale := body("prepare")
	fake.generation = uuid.New()
	call(stale, state, http.StatusConflict)
	checkACK := func(cmd, phase string, deadline *time.Time) {
		t.Helper()
		var ack greControlACK
		w := call(body(cmd), state, http.StatusOK)
		err := json.Unmarshal(w.Body.Bytes(), &ack)
		if err != nil || ack.NodeID != local || ack.PeerNodeID != peer || ack.Generation != fake.generation || ack.PeerGeneration != peerGen ||
			ack.LinkID != link || ack.AttemptID != attempt || ack.Revision != strconv.FormatUint(intent.Revision, 10) || string(ack.Phase) != phase ||
			(deadline == nil && ack.ExpiresAt != nil) || (deadline != nil && (ack.ExpiresAt == nil || !ack.ExpiresAt.Equal(*deadline))) {
			t.Fatalf("wrong ACK: %+v, err=%v", ack, err)
		}
	}
	checkACK("prepare", "prepared", &intent.ValidUntil)
	checkACK("probe", "probed", &intent.ValidUntil)
	confirmErr = errors.New("private synthetic peer failure")
	if w := call(body("activate"), state, http.StatusConflict); strings.Contains(w.Body.String(), confirmErr.Error()) {
		t.Fatal("internal error surfaced in response")
	}
	confirmErr = nil
	checkACK("activate", "activated", &intent.ValidUntil)
	call(body("remove"), state, http.StatusConflict)
	intent.Revision++
	intent.ValidUntil = time.Now().Add(15 * time.Second)
	checkACK("remove", "removed", nil)
	checkACK("remove", "removed", nil)
	call(body("activate"), state, http.StatusConflict)
}
