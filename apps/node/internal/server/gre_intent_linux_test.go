package server

import (
	"bytes"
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
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

func TestGREGenerationAndIntentUseAdmittedWire(t *testing.T) {
	cert := &x509.Certificate{Raw: []byte("synthetic panel leaf for GRE intent")}
	pin := sha256.Sum256(cert.Raw)
	verified := &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
	node, peer, link, attempt := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	peerGeneration := uuid.New()
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	newServer := func() *Server {
		t.Helper()
		s, err := New(Config{Logger: slog.Default(), Payload: &payload.Payload{NodeID: node.String(), PanelClientFingerprint: hex.EncodeToString(pin[:])}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	call := func(s *Server, verb, path string, body any, state *tls.ConnectionState, want int) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		var err error
		if body != nil {
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(verb, path, bytes.NewReader(raw))
		r.TLS = state
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s status=%d want=%d body=%s", verb, path, w.Code, want, w.Body.String())
		}
		return w
	}
	readGeneration := func(s *Server) wire.GREGeneration {
		t.Helper()
		w := call(s, http.MethodGet, wire.GREGenerationPath, nil, verified, http.StatusOK)
		var generation wire.GREGeneration
		if err := json.Unmarshal(w.Body.Bytes(), &generation); err != nil || generation.NodeID != node || generation.Generation == uuid.Nil || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("invalid boot generation: %v %v", generation, err)
		}
		return generation
	}
	s := newServer()
	call(s, http.MethodGet, wire.GREGenerationPath, nil, verified, http.StatusNotFound)
	call(s, http.MethodPost, wire.GREIntentPath, nil, verified, http.StatusNotFound)
	if err := s.installGREEndpoints(nil); !errors.Is(err, chain.ErrGREUnsupported) {
		t.Fatalf("missing local admission installed GRE routes: %v", err)
	}
	var fake *greControlFake
	var peerUnavailable bool
	resolutions := 0
	resolver := func(_ context.Context, i wire.GREAdmittedIntent, slot int, spec chain.GRESpec) (greAdmission, error) {
		resolutions++
		if slot != 3 || spec.LinkID != link || spec.InnerLocal.String() != "172.23.197.1" || i.PeerGeneration != peerGeneration {
			return greAdmission{}, errors.New("allocation is not authorized")
		}
		fake = &greControlFake{generation: i.Generation}
		if i.Revision == "8" {
			return greAdmission{coordinator: fake, withdraws: 7}, nil
		}
		return greAdmission{coordinator: fake, confirm: func(_ context.Context, _ chain.GREAttempt, phase chain.GREPhase) (chain.GREProof, error) {
			if peerUnavailable {
				return chain.GREProof{}, errors.New("synthetic authenticated peer unavailable")
			}
			return chain.GREProof{Phase: phase}, nil
		}}, nil
	}
	if err := s.installGREEndpointsWithClock(resolver, clock); err != nil {
		t.Fatal(err)
	}
	call(s, http.MethodGet, wire.GREGenerationPath, nil, nil, http.StatusUnauthorized)
	boot := readGeneration(s)
	if got := readGeneration(s); got != boot {
		t.Fatalf("generation changed within boot: %v %v", boot, got)
	}
	material := wire.ChainGRETunnel{LinkID: link.String(), Revision: "7", Iface: "gre-l3", LocalOuter: "198.51.100.2",
		RemoteOuter: "198.51.100.3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", MTU: 1400}
	intent := wire.GREAdmittedIntent{GREIdentity: wire.GREIdentity{NodeID: node, Generation: boot.Generation, LinkID: link,
		Revision: "7", AttemptID: attempt, PeerNodeID: peer, PeerGeneration: peerGeneration}, Material: material, ValidUntil: now.Add(20 * time.Second)}
	command := wire.GRECommand{GREIdentity: intent.GREIdentity, Command: wire.GREPrepare}
	call(s, http.MethodPost, wire.GREControlPath, command, verified, http.StatusConflict)
	call(s, http.MethodPost, wire.GREIntentPath, intent, nil, http.StatusUnauthorized)
	call(s, http.MethodGet, wire.GREIntentPath, nil, verified, http.StatusMethodNotAllowed)
	for _, tc := range []struct {
		name   string
		change func(*wire.GREAdmittedIntent)
		want   int
	}{
		{"wrong node", func(i *wire.GREAdmittedIntent) { i.NodeID = uuid.New() }, http.StatusForbidden},
		{"old generation", func(i *wire.GREAdmittedIntent) { i.Generation = uuid.New() }, http.StatusConflict},
		{"expired", func(i *wire.GREAdmittedIntent) { i.ValidUntil = now.Add(-time.Second) }, http.StatusConflict},
		{"too long", func(i *wire.GREAdmittedIntent) { i.ValidUntil = now.Add(31 * time.Second) }, http.StatusConflict},
		{"non UTC", func(i *wire.GREAdmittedIntent) { i.ValidUntil = i.ValidUntil.In(time.FixedZone("other", 3600)) }, http.StatusBadRequest},
		{"mismatched revision", func(i *wire.GREAdmittedIntent) { i.Material.Revision = "8" }, http.StatusBadRequest},
		{"mismatched link", func(i *wire.GREAdmittedIntent) { i.Material.LinkID = uuid.NewString() }, http.StatusBadRequest},
		{"shell input", func(i *wire.GREAdmittedIntent) { i.Material.Iface = "gre-l3;echo" }, http.StatusBadRequest},
		{"subnet", func(i *wire.GREAdmittedIntent) { i.Material.LocalInnerCIDR = "172.23.197.1/24" }, http.StatusBadRequest},
		{"public inner", func(i *wire.GREAdmittedIntent) { i.Material.RemoteInner = "203.0.113.17" }, http.StatusBadRequest},
		{"MTU", func(i *wire.GREAdmittedIntent) { i.Material.MTU = 1477 }, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := intent
			tc.change(&invalid)
			call(s, http.MethodPost, wire.GREIntentPath, invalid, verified, tc.want)
		})
	}
	body, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	extra := json.RawMessage(`{"command":"activate",` + string(body[1:]))
	duplicate := json.RawMessage(strings.Replace(string(body), `"iface":"gre-l3"`, `"iface":"gre-l3","iface":"gre-l4"`, 1))
	removeNull := json.RawMessage(`{"removeOnly":null,` + string(body[1:]))
	removeString := json.RawMessage(`{"removeOnly":"true",` + string(body[1:]))
	removeDuplicate := json.RawMessage(`{"removeOnly":true,"removeOnly":true,` + string(body[1:]))
	for _, raw := range []json.RawMessage{extra, duplicate, removeNull, removeString, removeDuplicate} {
		call(s, http.MethodPost, wire.GREIntentPath, raw, verified, http.StatusBadRequest)
	}
	if resolutions != 0 {
		t.Fatal("invalid intent reached the resolver")
	}
	for range 2 {
		w := call(s, http.MethodPost, wire.GREIntentPath, intent, verified, http.StatusNoContent)
		if w.Body.Len() != 0 || fake.phase != "" {
			t.Fatal("intent applied a phase")
		}
	}
	if resolutions != 1 {
		t.Fatalf("exact replay resolved %d times", resolutions)
	}
	first := fake
	extended := intent
	extended.ValidUntil = intent.ValidUntil.Add(time.Second)
	call(s, http.MethodPost, wire.GREIntentPath, extended, verified, http.StatusConflict)
	call(s, http.MethodPost, wire.GREControlPath, command, verified, http.StatusOK)
	command.Command = wire.GREProbe
	peerUnavailable = true
	call(s, http.MethodPost, wire.GREControlPath, command, verified, http.StatusConflict)
	if first.phase != chain.GREPrepared {
		t.Fatal("probe accepted without the coordinator's peer proof")
	}
	peerUnavailable = false
	call(s, http.MethodPost, wire.GREControlPath, command, verified, http.StatusOK)
	command.Command = wire.GREActivate
	call(s, http.MethodPost, wire.GREControlPath, command, verified, http.StatusOK)
	cleanup := intent
	cleanup.Revision, cleanup.Material.Revision = "8", "8"
	cleanup.RemoveOnly = true
	cleanup.ValidUntil = now.Add(30 * time.Second)
	call(s, http.MethodPost, wire.GREIntentPath, cleanup, verified, http.StatusNoContent)
	call(s, http.MethodPost, wire.GREControlPath, command, verified, http.StatusConflict)
	remove := wire.GRECommand{GREIdentity: cleanup.GREIdentity, Command: wire.GRERemove}
	peerUnavailable = true
	t.Run("remove only after 31 seconds without delivery", func(t *testing.T) {
		now = now.Add(31 * time.Second)
		call(s, http.MethodPost, wire.GREControlPath, remove, verified, http.StatusConflict)
		call(s, http.MethodPost, wire.GREIntentPath, cleanup, verified, http.StatusConflict)
		cleanup.ValidUntil = now.Add(30 * time.Second)
		for _, otherPhase := range []wire.GREPhase{wire.GREPrepare, wire.GREProbe, wire.GREActivate} {
			forged := wire.GRECommand{GREIdentity: cleanup.GREIdentity, Command: otherPhase}
			call(s, http.MethodPost, wire.GREControlPath, forged, verified, http.StatusConflict)
		}
		for range 2 {
			call(s, http.MethodPost, wire.GREIntentPath, cleanup, verified, http.StatusNoContent)
			w := call(s, http.MethodPost, wire.GREControlPath, remove, verified, http.StatusOK)
			var ack wire.GREACK
			if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil || ack.Phase != wire.GRERemoved ||
				ack.GREIdentity != cleanup.GREIdentity || ack.ExpiresAt != nil {
				t.Fatalf("wrong cleanup ACK: %v %v", ack, err)
			}
		}
		if !first.removed || fake.removed {
			t.Fatal("remove failed to close the existing coordinator")
		}
	})
	wrongMode := cleanup
	wrongMode.RemoveOnly = false
	call(s, http.MethodPost, wire.GREIntentPath, wrongMode, verified, http.StatusConflict)
	wrongMode.Revision, wrongMode.Material.Revision = "9", "9"
	call(s, http.MethodPost, wire.GREIntentPath, wrongMode, verified, http.StatusConflict)
	retargeted := cleanup
	retargeted.PeerGeneration = uuid.New()
	call(s, http.MethodPost, wire.GREIntentPath, retargeted, verified, http.StatusConflict)
	changed := cleanup
	changed.Material.MTU++
	call(s, http.MethodPost, wire.GREIntentPath, changed, verified, http.StatusConflict)
	now = now.Add(time.Second)
	cleanup.ValidUntil = now.Add(30 * time.Second)
	call(s, http.MethodPost, wire.GREIntentPath, cleanup, verified, http.StatusNoContent)
	call(s, http.MethodPost, wire.GREControlPath, remove, verified, http.StatusOK)
	restarted := newServer()
	if err := restarted.installGREEndpointsWithClock(resolver, clock); err != nil {
		t.Fatal(err)
	}
	newBoot := readGeneration(restarted)
	if newBoot.Generation == boot.Generation {
		t.Fatal("restart retained old generation")
	}
	call(restarted, http.MethodPost, wire.GREIntentPath, intent, verified, http.StatusConflict)
	call(restarted, http.MethodPost, wire.GREControlPath, command, verified, http.StatusConflict)
	call(restarted, http.MethodPost, wire.GREIntentPath, cleanup, verified, http.StatusConflict)
	cleanup.Generation = newBoot.Generation
	call(restarted, http.MethodPost, wire.GREIntentPath, cleanup, verified, http.StatusNoContent)
	remove.GREIdentity = cleanup.GREIdentity
	call(restarted, http.MethodPost, wire.GREControlPath, remove, verified, http.StatusOK)
}
