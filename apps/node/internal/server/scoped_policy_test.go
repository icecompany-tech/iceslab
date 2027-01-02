package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestScopedPushRoutes(t *testing.T) {
	s := new(Server)
	h := s.routes()
	for _, path := range []string{"/applyInboundsProfiled", "/reconcileEntryUserProfiled", "/v2/reconcileEntryUserProfiled", "/applyInboundsGated", "/reconcileEntryUserGated", "/v2/reconcileEntryUserGated", "/applyInboundsScoped", "/reconcileEntryUserScoped", "/v2/reconcileEntryUserScoped"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("route %s: %d", path, w.Code)
		}
	}
}

type refusedProfileCore struct{ entryPushRecorder }

func (a *refusedProfileCore) ApplyCascade(json.RawMessage) error {
	a.cascades++
	return context.Canceled
}

func TestProfiledPushRequiresSuccessfulCascade(t *testing.T) {
	requireDurableRevisionFS(t)
	xr := &refusedProfileCore{}
	xr.name, xr.engine, xr.running = "xray", "xray", true
	path := filepath.Join(t.TempDir(), "entry.json")
	agent := serverWithStore(t, path, xr)
	agent.cfg.Chain = pickyChain(t)
	handover := entryJSON(map[string]any{"routingRules": testEntryRules([]string{entryBob}, nil)})
	req := dto.ApplyInboundsRequest{
		Inbounds: []dto.InboundDto{{ID: entryBinding, Protocol: "xray", Config: json.RawMessage(`{"subprotocol":"vless"}`)}},
		Policy:   json.RawMessage(`{"rules":[{"match":{"domain":["domain:test"]},"action":{"kind":"direct"}}]}`),
		Chain:    blockWithPort(26000, string(handover), `{"log":{"level":"warn"}}`),
	}
	w := entryCall(t, agent, "/applyInboundsProfiled", req, "", http.StatusServiceUnavailable)
	if xr.cascades != 1 || len(xr.appliedPorts) != 0 || !bytes.Contains(w.Body.Bytes(), []byte("ENTRY_NOT_READY")) {
		t.Fatal("refused fragments reached inbounds")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("refused profile persisted")
	}
}

type entryPushRecorder struct {
	recordingCore
	cascades int
	last     json.RawMessage
}

func (r *entryPushRecorder) ApplyCascade(raw json.RawMessage) error {
	r.cascades++
	r.last = raw
	return nil
}

func (r *entryPushRecorder) requireUntouched(t *testing.T) {
	t.Helper()
	if r.cascades != 0 || r.policy != nil || r.dns != nil || len(r.appliedPorts) != 0 || len(r.retained) != 0 {
		t.Fatalf("refused chain changed Xray: cascade=%t policy=%t dns=%t inbound=%t retain=%t", r.cascades != 0, r.policy != nil, r.dns != nil, len(r.appliedPorts) != 0, len(r.retained) != 0)
	}
}

func TestGatedHandoverRestoresOnlyRunningChain(t *testing.T) {
	requireDurableRevisionFS(t)
	xr := &entryPushRecorder{}
	xr.name, xr.engine, xr.running = "xray", "xray", true
	path := filepath.Join(t.TempDir(), "entry.json")
	agent := serverWithStore(t, path, xr)
	agent.cfg.Chain = pickyChain(t)
	handover := entryJSON(map[string]any{"routingRules": testEntryRules([]string{entryBob}, nil)})
	req := dto.ApplyInboundsRequest{
		Inbounds: []dto.InboundDto{{ID: entryBinding, Protocol: "xray", Config: json.RawMessage(`{"subprotocol":"vless"}`)}},
		Policy:   json.RawMessage(`{"rules":[]}`),
		Dns:      json.RawMessage(`{"servers":[{"address":"127.0.0.1"}]}`),
		Chain:    blockWithPort(26000, string(handover), `{"log":{"level":"warn"}}`),
		Cascade:  &dto.NodeCascade{Engine: "xray", Fragments: json.RawMessage(oldHandover)},
	}
	if os.WriteFile(path, entryJSON(req), 0600) != nil {
		t.Fatal("write synthetic handover")
	}
	agent.restoreFromStore(context.Background())
	if xr.cascades != 1 || !bytes.Equal(xr.last, handover) || !bytes.Equal(xr.policy, req.Policy) || !bytes.Equal(xr.dns, req.Dns) || len(xr.appliedPorts) != 1 {
		t.Fatal("running handover did not restore the guarded drawing and settings")
	}
	// The manager keeps the previous chain running after rejecting a change.
	// Its good health must not authorize the new policy.
	req.Chain = blockWithPort(27000, string(handover), `{"refuse-me":true}`)
	req.Policy = json.RawMessage(`{"rules":[{"kind":"block"}]}`)
	req.Dns = json.RawMessage(`{"servers":[]}`)
	*xr = entryPushRecorder{recordingCore: recordingCore{fakeCore: xr.fakeCore}}
	out := agent.applyPushKept(context.Background(), req, nil)
	if !out.entryRefused || !out.chainRefused || !agent.cfg.Chain.Active() {
		t.Fatal("refusal with running previous chain not observed")
	}
	xr.requireUntouched(t)
}

func TestFullPushKeepsPreviousEntryTags(t *testing.T) {
	s := new(Server)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "entry.json")
	makeReq := func(chain bool, tags string) dto.ApplyInboundsRequest {
		req := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{{ID: entryBinding, Protocol: "xray", Config: json.RawMessage(`{"subprotocol":"vless"}`)}}}
		if tags == "" {
			return req
		}
		rules := testEntryRules([]string{entryBob}, nil)
		rules[len(rules)-1] = entryJSON(map[string]any{"type": "field", "vlessRoute": tags, "outboundTag": "blocked"})
		raw := entryJSON(map[string]any{"routingRules": rules})
		if chain {
			req.Chain = &dto.NodeChain{UserCore: &dto.ChainUserCore{Engine: "xray", Fragments: raw}}
		} else {
			req.Cascade = &dto.NodeCascade{Engine: "xray", Fragments: raw}
		}
		return req
	}
	for _, chain := range []bool{false, true} {
		old := makeReq(chain, "1,2")
		body := entryJSON(old)
		if os.WriteFile(s.cfg.InboundsStorePath, body, 0600) != nil {
			t.Fatal("write synthetic snapshot")
		}
		for _, next := range []bool{false, true} {
			for _, tags := range []string{"1", "", "1,2", "1,2,3"} {
				w := httptest.NewRecorder()
				_, ok := s.allowEntryPush(w, makeReq(next, tags))
				want := tags == "1,2" || tags == "1,2,3"
				if ok != want || !want && w.Code != http.StatusConflict {
					t.Fatalf("chain=%v next=%v tags=%s wrong decision", chain, next, tags)
				}
			}
		}
		// A compatible handover can arrive with an obsolete legacy copy.
		// Without a running chain the latter must never reach Xray, even
		// when there is no active entry owner (including restore).
		for _, legacy := range []string{"1", ""} {
			next := makeReq(true, "1,2")
			next.Cascade = makeReq(false, legacy).Cascade
			next.Policy = json.RawMessage(`{"rules":[]}`)
			next.Dns = json.RawMessage(`{"servers":[{"address":"127.0.0.1"}]}`)
			next.Chain = blockWithPort(27000, string(next.Chain.UserCore.Fragments), `{"refuse-me":true}`)
			for _, manager := range []bool{false, true} {
				xr := &entryPushRecorder{}
				xr.name, xr.engine, xr.running = "xray", "xray", true
				agent := newServerWith(t, xr)
				if manager {
					agent.cfg.Chain = pickyChain(t)
				}
				agent.cfg.InboundsStorePath = s.cfg.InboundsStorePath
				owned, allowed := agent.allowEntryPush(httptest.NewRecorder(), next)
				if owned || !allowed {
					t.Fatal("valid handover should reach chain admission")
				}
				out := agent.applyPushKept(context.Background(), next, &keptBlocks{entryOwned: owned})
				if !out.entryRefused || out.failed == 0 {
					t.Fatal("unavailable chain accepted")
				}
				xr.requireUntouched(t)
				agent.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "restore.json")
				if os.WriteFile(agent.cfg.InboundsStorePath, entryJSON(next), 0600) != nil {
					t.Fatal("write synthetic handover")
				}
				agent.restoreFromStore(context.Background())
				xr.requireUntouched(t)
			}
		}
		if _, ok := s.allowEntryPush(httptest.NewRecorder(), dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{}}); !ok {
			t.Fatal("complete retirement refused")
		}
		if stored, err := os.ReadFile(s.cfg.InboundsStorePath); err != nil || !bytes.Equal(stored, body) {
			t.Fatal("preflight modified accepted state")
		}
	}
}
