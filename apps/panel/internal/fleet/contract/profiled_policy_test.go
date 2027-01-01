package contract

import (
	"context"
	"encoding/json"
	"errors"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The immediately preceding agent accepts Gated and could acknowledge
// p0 in place of the requested profile. Neither 404 nor a generic 200
// from an intermediary constitutes a profile-aware receipt.
func TestProfiledPolicyMTLS(t *testing.T) {
	policy := json.RawMessage(`{"rules":[{"match":{"domain":["domain:test"]},"action":{"kind":"cascade","exit":"cascade-link-out-chain-d2","users":["` + transportUser + `"]}}]}`)
	rules := json.RawMessage(`[{"type":"field","vlessRoute":"5889","outboundTag":"cascade-link-out-chain-d1-p23"}]`)
	drawing := wire.EntryDrawing{Mode: "handover", BaseDigest: strings.Repeat("0b", 32), RoutingRules: rules, Policy: policy}
	digest, err := wire.EntryDrawingDigest(drawing)
	if err != nil {
		t.Fatal(err)
	}
	full := wire.ApplyInboundsRequest{Policy: policy, Chain: &wire.NodeChain{UserCore: &wire.ChainUserCore{Engine: "xray", Fragments: json.RawMessage(`{"routingRules":` + string(rules) + `}`)}}, Inbounds: []wire.InboundDto{{Protocol: "xray"}}}
	p := newTransportTestPKI(t)
	// A peer that waits for request EOF before sending a response cannot
	// participate. Cancellation must unblock the writer as well as the reader.
	started := make(chan struct{}, 1)
	drained := make(chan struct{}, 1)
	addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/reconcileEntryUserWatchedProfiled" || http.NewResponseController(w).SetReadDeadline(time.Now().Add(6*time.Second)) != nil {
			t.Error("unexpected non-duplex request")
			return
		}
		var frame reconcileEntryCommand
		if json.NewDecoder(r.Body).Decode(&frame) != nil || frame.DrawingDigest != digest {
			t.Error("missing profile frame")
			return
		}
		started <- struct{}{}
		_, _ = io.Copy(io.Discard, r.Body)
		drained <- struct{}{}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	legacy, target := p.transport(t, addr)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		u := wire.AddUserRequest{UserID: transportUser, Username: "fixture", InboundIDs: &[]string{"binding-a"}}
		result <- legacy.AddEntryUser(ctx, target.id, u, transportRevision, strings.Repeat("c0", 32), drawing, digest)
	}()
	select {
	case <-started:
		cancel()
	case <-time.After(3 * time.Second):
		t.Fatal("legacy peer never received command")
	}
	deadline := time.After(3 * time.Second)
	select {
	case e := <-result:
		if !errors.Is(e, ErrAgentUnconfirmed) {
			t.Fatal("cancelled watch accepted")
		}
	case <-deadline:
		t.Fatal("non-duplex client stuck on cancellation")
	}
	select {
	case <-drained:
	case <-deadline:
		t.Fatal("non-duplex server still waiting for EOF")
	}
	const epoch = "abababababababababababababababababababababababababababababababab"
	for _, mode := range []string{"old", "generic", "duplicate", "no-pulse", "current", "empty-policy"} {
		if mode == "empty-policy" {
			mode = "current"
			policy = json.RawMessage(`{"rules":[]}`)
			drawing.Policy = policy
			digest, err = wire.EntryDrawingDigest(drawing)
			if err != nil {
				t.Fatal(err)
			}
		}
		paths := make(chan string, 8)
		addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.URL.RawQuery != "" {
				t.Error("unverified request")
			}
			watch := strings.HasSuffix(r.URL.Path, "WatchedProfiled")
			if watch {
				if http.NewResponseController(w).EnableFullDuplex() != nil {
					t.Error("full duplex unavailable")
					return
				}
			}
			paths <- r.URL.Path
			if mode == "old" && strings.HasSuffix(r.URL.Path, "Profiled") {
				w.WriteHeader(404)
				return
			}
			if mode == "duplicate" {
				w.Header().Add("X-IceSlab-Chain-Profile", "1")
			}
			if mode == "duplicate" || mode == "current" || mode == "no-pulse" && watch {
				w.Header().Add("X-IceSlab-Chain-Profile", "1")
			}
			if strings.HasPrefix(r.URL.Path, "/applyInbounds") {
				var req wire.ApplyInboundsRequest
				if json.NewDecoder(r.Body).Decode(&req) != nil || string(req.Policy) != string(policy) || req.Chain == nil || req.Chain.UserCore == nil || string(req.Chain.UserCore.Fragments) != string(full.Chain.UserCore.Fragments) {
					t.Error("full push changed")
				}
				_, _ = w.Write([]byte(`{"ok":true,"applied":1,"skipped":0}`))
				return
			}
			var req reconcileEntryCommand
			required := ""
			if strings.HasPrefix(r.URL.Path, "/v2/") {
				required = epoch
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.DrawingDigest != digest || string(req.Drawing.Policy) != string(policy) || string(req.Drawing.RoutingRules) != string(rules) || req.RequiredRosterEpoch != required {
				t.Error("entry changed")
			}
			w.Header().Set("X-IceSlab-AWG-Check", "1")
			_, _ = w.Write([]byte(strings.Replace(testAck, "}", `,"drawingDigest":"`+digest+`"}`, 1) + "\n"))
			if mode == "current" && watch {
				ctrl := http.NewResponseController(w)
				if ctrl.Flush() != nil {
					t.Error("flush")
					return
				}
				var p [1]byte
				if _, e := io.ReadFull(r.Body, p[:]); e != nil || p[0] != '.' {
					t.Error("missing first pulse")
					return
				}
				_, _ = w.Write(p[:])
				_ = ctrl.Flush()
			}
		})
		tr, db := p.transport(t, addr)
		check := func(path string, err error) {
			t.Helper()
			want := ErrAgentUnconfirmed
			switch mode {
			case "old":
				want = ErrAgentUnsupported
				if strings.HasPrefix(path, "/v2/") {
					want = ErrAgentAWGUnsupported
				}
			case "current":
				want = nil
			}
			if len(paths) != 1 || <-paths != path || !errors.Is(err, want) {
				t.Fatalf("%s %s: wrong path, retry or receipt", mode, path)
			}
		}
		if string(policy) != `{"rules":[]}` {
			_, err = tr.ApplyInbounds(t.Context(), db.id, full)
			check("/applyInboundsProfiled", err)
		}
		u := wire.AddUserRequest{UserID: transportUser, Username: "fixture", InboundIDs: &[]string{"binding-a"}}
		state := strings.Repeat("c0", 32)
		check("/reconcileEntryUserWatchedProfiled", tr.AddEntryUser(t.Context(), db.id, u, transportRevision, state, drawing, digest))
		u.Credentials.AmneziaWGAllowedIP = "10.77.0.2/32"
		check("/v2/reconcileEntryUserWatchedProfiled", tr.RestoreEntryUser(t.Context(), db.id, u, transportRevision, state, drawing, digest, epoch))
	}
}
