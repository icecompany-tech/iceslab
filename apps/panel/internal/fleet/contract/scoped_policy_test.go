package contract

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// A legacy agent accepts the old routes and can partially apply a push after
// refusing the policy. No scoped request may ever reach those routes.
func TestScopedPolicyRequiresNewAgent(t *testing.T) {
	paths := make(chan string, 10)
	p := newTransportTestPKI(t)
	addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("missing mTLS POST")
		}
		paths <- r.URL.Path
		if r.URL.Path == "/applyInbounds" || strings.HasSuffix(r.URL.Path, "Scoped") {
			_, _ = w.Write([]byte(`{"ok":true,"applied":0,"skipped":0}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	tr, db := p.transport(t, addr)
	check := func(path string) {
		t.Helper()
		if len(paths) != 1 || <-paths != path {
			t.Fatal("wrong route or retry")
		}
	}
	policy := json.RawMessage(`{"rules":[{"match":{"domain":["domain:test"]},"action":{"kind":"block-users","users":["11111111-1111-4111-8111-111111111111"]}}]}`)
	_, err := tr.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Policy: policy, Inbounds: []wire.InboundDto{{Protocol: "xray"}}})
	if !errors.Is(err, ErrAgentUnsupported) {
		t.Fatal("legacy agent accepted scoped push")
	}
	check("/applyInboundsGated")
	drawing := wire.EntryDrawing{Mode: "legacy", BaseDigest: strings.Repeat("0b", 32), RoutingRules: json.RawMessage("[]"), Policy: policy}
	digest, err := wire.EntryDrawingDigest(drawing)
	if err != nil {
		t.Fatal(err)
	}
	u := wire.AddUserRequest{UserID: transportUser, Username: "fixture", InboundIDs: &[]string{"binding-a"}}
	err = tr.AddEntryUser(t.Context(), db.id, u, transportRevision, strings.Repeat("c0", 32), drawing, digest)
	if !errors.Is(err, ErrAgentUnsupported) {
		t.Fatal("legacy agent accepted scoped entry")
	}
	check("/reconcileEntryUserGated")
	u.Credentials.AmneziaWGAllowedIP = "10.77.0.2/32"
	err = tr.RestoreEntryUser(t.Context(), db.id, u, transportRevision, strings.Repeat("c0", 32), drawing, digest, strings.Repeat("ab", 32))
	if !errors.Is(err, ErrAgentAWGUnsupported) {
		t.Fatal("mixed scope lost AWG contract")
	}
	check("/v2/reconcileEntryUserGated")
	if _, err = tr.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Policy: json.RawMessage(`{"rules":[]}`), Inbounds: []wire.InboundDto{}}); err != nil {
		t.Fatal("ordinary push changed")
	}
	check("/applyInbounds")
}

func TestScopedPolicyOverMTLS(t *testing.T) {
	policy := json.RawMessage(`{"rules":[{"match":{"domain":["domain:test"]},"action":{"kind":"block-users","users":["11111111-1111-4111-8111-111111111111"]}}]}`)
	drawing := wire.EntryDrawing{Mode: "legacy", BaseDigest: strings.Repeat("0b", 32), RoutingRules: json.RawMessage("[]"), Policy: policy}
	digest, err := wire.EntryDrawingDigest(drawing)
	if err != nil {
		t.Fatal(err)
	}
	p := newTransportTestPKI(t)
	paths := make(chan string, 4)
	addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("missing mTLS POST")
		}
		paths <- r.URL.Path
		switch r.URL.Path {
		case "/applyInboundsGated":
			var req wire.ApplyInboundsRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || string(req.Policy) != string(policy) {
				t.Error("scoped policy lost")
			}
			_, _ = w.Write([]byte(`{"ok":true,"applied":1,"skipped":0}`))
		case "/reconcileEntryUserGated", "/v2/reconcileEntryUserGated":
			var req reconcileEntryCommand
			if json.NewDecoder(r.Body).Decode(&req) != nil || string(req.Drawing.Policy) != string(policy) || req.DrawingDigest != digest || (req.RequiredRosterEpoch != "") != (r.URL.Path == "/v2/reconcileEntryUserGated") {
				t.Error("entry scope changed")
			}
			w.Header().Set("X-IceSlab-AWG-Check", "1")
			_, _ = w.Write([]byte(strings.Replace(testAck, "}", `,"drawingDigest":"`+digest+`"}`, 1)))
		default:
			t.Error("unexpected route")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	tr, db := p.transport(t, addr)
	ack, err := tr.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Policy: policy, Inbounds: []wire.InboundDto{{Protocol: "xray"}}})
	if err != nil || ack.Applied != 1 {
		t.Fatal("missing inbound ACK")
	}
	u := wire.AddUserRequest{UserID: transportUser, Username: "fixture", InboundIDs: &[]string{"binding-a"}}
	if tr.AddEntryUser(t.Context(), db.id, u, transportRevision, strings.Repeat("c0", 32), drawing, digest) != nil {
		t.Fatal("missing entry ACK")
	}
	u.Credentials.AmneziaWGAllowedIP = "10.77.0.2/32"
	if tr.RestoreEntryUser(t.Context(), db.id, u, transportRevision, strings.Repeat("c0", 32), drawing, digest, strings.Repeat("ab", 32)) != nil {
		t.Fatal("missing restore ACK")
	}
	if len(paths) != 3 || <-paths != "/applyInboundsGated" || <-paths != "/reconcileEntryUserGated" || <-paths != "/v2/reconcileEntryUserGated" {
		t.Fatal("wrong path sequence")
	}
}

// No block-users action is necessary to cause a fallthrough: an ordinary
// Direct exception may also match before a revoked direction's final trap.
func TestEntryTrapNeedsScopedAgent(t *testing.T) {
	p := newTransportTestPKI(t)
	paths := make(chan string, 8)
	addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		w.WriteHeader(http.StatusNotFound)
	})
	tr, db := p.transport(t, addr)
	policy := json.RawMessage(`{"rules":[{"match":{"domain":["domain:direct.invalid"]},"action":{"kind":"direct"}}]}`)
	trap := json.RawMessage(`[{"type":"field","vlessRoute":"1,2","outboundTag":"blocked"}]`)
	fragments := json.RawMessage(`{"routingRules":` + string(trap) + `}`)
	for _, req := range []wire.ApplyInboundsRequest{
		{Policy: policy, Cascade: &wire.NodeCascade{Engine: "xray", Fragments: fragments}},
		{Policy: policy, Chain: &wire.NodeChain{UserCore: &wire.ChainUserCore{Engine: "xray", Fragments: fragments}}},
	} {
		path := "/applyInboundsGated"
		if req.Chain != nil {
			path = "/applyInboundsProfiled"
		}
		if _, err := tr.ApplyInbounds(t.Context(), db.id, req); !errors.Is(err, ErrAgentUnsupported) || len(paths) != 1 || <-paths != path {
			t.Fatal("old agent received gated policy")
		}
	}
	d := wire.EntryDrawing{Mode: "handover", BaseDigest: strings.Repeat("0b", 32), RoutingRules: trap, Policy: policy}
	hash, err := wire.EntryDrawingDigest(d)
	if err != nil {
		t.Fatal(err)
	}
	u := wire.AddUserRequest{UserID: transportUser, Username: "fixture", InboundIDs: &[]string{"binding-a"}}
	if err := tr.AddEntryUser(t.Context(), db.id, u, transportRevision, strings.Repeat("c0", 32), d, hash); !errors.Is(err, ErrAgentUnsupported) || len(paths) != 1 || <-paths != "/reconcileEntryUserProfiled" {
		t.Fatal("old agent received gated entry")
	}
	if _, err := tr.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Policy: policy}); !errors.Is(err, ErrAgentUnsupported) || len(paths) != 1 || <-paths != "/applyInbounds" {
		t.Fatal("ordinary path changed")
	}
}
