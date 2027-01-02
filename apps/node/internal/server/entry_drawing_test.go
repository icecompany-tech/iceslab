package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestEntryDrawingWireVector(t *testing.T) {
	f, err := entryObject(json.RawMessage(`{"outbounds":[{"tag":"leg-2"}],"routingRules":[],"inbounds":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	d := entryDrawing{Mode: "legacy", BaseDigest: entryGeometry("legacy", f, nil), RoutingRules: []json.RawMessage{json.RawMessage(`{"vlessRoute":"2","user":["alice"],"outboundTag":"leg-2"}`)}, Policy: json.RawMessage("null")}
	if d.BaseDigest != "2f01659da5341e1b5eafbca11760d95ea874a9dc152ae0931fa51e39ee9a8b2e" || entryDigest(d) != "e9882174afa2bb00e6a8dfa799baab4eb6e29c65e5711975037239b550994aa2" {
		t.Fatal("panel/agent canonical digest mismatch")
	}
}

func entryJSON(v any) json.RawMessage {
	b, e := json.Marshal(v)
	if e != nil {
		panic(e)
	}
	return b
}

const entryAlice = "11111111-1111-4111-8111-111111111111"
const entryBob = "22222222-2222-4222-8222-222222222222"
const entryBinding = "cdcdcdcd-2222-4222-8222-222222222222"

func testEntryRules(first, second []string) []json.RawMessage {
	var out []json.RawMessage
	for i, users := range [][]string{first, second} {
		if len(users) == 0 {
			continue
		}
		tag := []string{"1", "2"}[i]
		out = append(out, entryJSON(map[string]any{"type": "field", "vlessRoute": tag, "user": users, "outboundTag": "cascade-link-out-d" + tag + "-0"}))
	}
	return append(out, entryJSON(map[string]any{"type": "field", "vlessRoute": "1,2", "outboundTag": "blocked"}))
}

func entryCall(t *testing.T, s *Server, path string, body any, match string, want int) *httptest.ResponseRecorder {
	t.Helper()
	b := []byte{}
	if body != nil {
		b = entryJSON(body)
	}
	r := httptest.NewRequest("POST", path, bytes.NewReader(b))
	if match != "" {
		r.Header.Set("If-Match", "\""+match+"\"")
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s got %d want %d: %s", path, w.Code, want, w.Body)
	}
	return w
}

func entryRequestFor(t *testing.T, s *Server, id, credential string, rev int64, ids []string, rules []json.RawMessage) entryRequest {
	t.Helper()
	v, e := s.entryView()
	if e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/entryDrawingState", nil))
	var state struct{ Mode, StateDigest string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &state) != nil || state.StateDigest != v.state {
		t.Fatalf("invalid entry state %d", w.Code)
	}
	d := v.drawing
	d.RoutingRules = rules
	return entryRequest{UserID: id, Revision: rev, Add: &dto.AddUserRequest{UserID: id, Username: "test", InboundIDs: &ids, Credentials: dto.ProtocolCredentials{XrayUUID: credential, HysteriaPassword: "fixture"}}, Expected: state.StateDigest, Drawing: d, Digest: entryDigest(d)}
}

type entryStub struct {
	scopedAdapter
	rules   []json.RawMessage
	applies int
}

func (*entryStub) ServesEntryVLESS(ids []string) bool { return len(ids) > 0 }
func (a *entryStub) EntryDrawingProof(raw, policy json.RawMessage, pending bool) (string, string, bool) {
	var f struct{ RoutingRules []json.RawMessage }
	_ = json.Unmarshal(raw, &f)
	same := entryDigest(a.rules) == entryDigest(f.RoutingRules)
	return "legacy", entryDigest(a.rules), a.Healthy() && (same || pending)
}
func (a *entryStub) ApplyEntryDrawing(_ context.Context, raw, _ json.RawMessage, stage func() error) error {
	if err := stage(); err != nil {
		return err
	}
	var f struct{ RoutingRules []json.RawMessage }
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	a.applies++
	a.rules = f.RoutingRules
	return nil
}

func TestEntryProtectedRestoreRequiresItsHandover(t *testing.T) {
	requireDurableRevisionFS(t)
	xr := &cascadeCore{fakeCore: fakeCore{name: "xray", engine: "xray", running: true}}
	s := newServerWith(t, xr)
	req := dto.ApplyInboundsRequest{Cascade: &dto.NodeCascade{Engine: "xray", Fragments: entryJSON(map[string]any{"outbounds": []any{}})}, Chain: blockWithPort(26000, oldHandover, "{}")}
	result := s.applyPushKept(context.Background(), req, &keptBlocks{entryOwned: true})
	if !result.entryRefused || result.failed == 0 || len(xr.got) != 0 {
		t.Fatal("protected restore accepted the transitional legacy fragments without its chain")
	}
}

func TestEntryProtectedRulesAndOldRoutes(t *testing.T) {
	base := entryDrawing{RoutingRules: testEntryRules([]string{entryBob}, nil)}
	good := entryDrawing{RoutingRules: testEntryRules(nil, []string{entryAlice})}
	if !good.closes(base) {
		t.Fatal("complete replacement refused")
	}
	for _, rules := range [][]json.RawMessage{
		{entryJSON(map[string]any{"type": "field", "vlessRoute": "1", "outboundTag": "direct"}), good.RoutingRules[1]},
		{entryJSON(map[string]any{"type": "field", "vlessRoute": "1", "user": []string{}, "outboundTag": "direct"}), good.RoutingRules[1]},
		{entryJSON(map[string]any{"type": "field", "vlessRoute": "2", "outboundTag": "blocked"})},
		{entryJSON(map[string]any{"type": "field", "vlessRoute": "1,2", "outboundTag": "blocked", "domain": []string{"local.test"}})},
	} {
		if (entryDrawing{RoutingRules: rules}).closes(base) {
			t.Fatal("incomplete entry gate accepted")
		}
	}
}

func rosterEpoch(t *testing.T, s *Server, expectOwned bool) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, httptest.NewRequest("GET", "/entryRosterEpoch", nil))
	var got struct {
		Epoch string
		Owned bool
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Owned != expectOwned || !validEntryHash(got.Epoch) {
		t.Fatalf("invalid roster epoch, HTTP %d", w.Code)
	}
	return got.Epoch
}

func TestEntryFenceConflictsNoopMixedAndHandback(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &entryStub{scopedAdapter: scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}, rules: testEntryRules([]string{entryBob}, nil)}
	other := &fakeAdapter{name: "hysteria", engine: "hysteria"}
	ss := &fakeAdapter{name: "shadowsocks", engine: "xray"}
	wg := &revisionPeerDevice{scopedAdapter: scopedAdapter{fakeAdapter: fakeAdapter{name: "amneziawg"}}}
	s := newServerWith(t, a, other, ss, wg)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	s.revisions = newUserRevisionStore(s.cfg.InboundsStorePath)
	s.accepted = map[string]core.CoreAdapter{entryBinding: a, "hy": other}
	s.owners = s.accepted
	original := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{{ID: entryBinding, Protocol: "xray"}}, Cascade: &dto.NodeCascade{Engine: "xray", Fragments: entryJSON(map[string]any{"inbounds": []any{}, "outbounds": []any{map[string]any{"tag": "cascade-link-out-d1-0"}}, "routingRules": a.rules})}}
	if err := writePushStore(s.cfg.InboundsStorePath, original); err != nil {
		t.Fatal(err)
	}
	stopEpoch := rosterEpoch(t, s, false)
	both := testEntryRules([]string{entryBob}, []string{entryAlice})
	first := entryRequestFor(t, s, entryAlice, entryAlice, 5, []string{entryBinding}, both)
	stale := entryRequestFor(t, s, entryBob, entryBob, 6, []string{entryBinding}, both)
	requireAWGMarker(t, entryCall(t, s, "/v2/reconcileEntryUser", first, "", 200), true)
	requireAWGMarker(t, entryCall(t, s, "/reconcileEntryUser", first, "", 200), true)
	wg.live = []string{"unexpected"}
	requireAWGMarker(t, entryCall(t, s, "/v2/reconcileEntryUser", first, "", 503), false)
	view, err := s.entryView()
	if err != nil {
		t.Fatal(err)
	}
	first.Expected = view.state
	requireAWGMarker(t, entryCall(t, s, "/reconcileEntryUser", first, "", 200), true)
	claimEpoch := rosterEpoch(t, s, true)
	if claimEpoch == stopEpoch {
		t.Fatal("new claim reused unowned epoch")
	}
	entryCall(t, s, "/reconcileEntryUser", stale, "", 409)
	entryCall(t, s, "/applyInbounds", original, "", 409)
	entryCall(t, s, "/addUser", first.Add, "", 409)
	entryCall(t, s, "/reconcileUser", map[string]any{"userId": entryAlice, "revision": 9, "add": first.Add}, "", 409)
	second := entryRequestFor(t, s, entryBob, entryBob, 6, []string{"hy"}, both)
	second.RequiredRosterEpoch = entryJSON(claimEpoch)
	entryCall(t, s, "/reconcileEntryUser", second, "", 200)
	if a.applies != 1 || len(other.added) == 0 || other.added[len(other.added)-1].UserID != entryBob || a.removed[len(a.removed)-1] != entryBob {
		t.Fatalf("draws=%d or mixed scope incorrect", a.applies)
	}
	entryCall(t, s, "/reconcileUser", map[string]any{"userId": entryAlice, "revision": 8}, "", 200)
	entryCall(t, s, "/reconcileEntryUser", first, "", 409)
	v, e := s.entryView()
	if e != nil {
		t.Fatal(e)
	}
	if rosterEpoch(t, s, true) != claimEpoch {
		t.Fatal("ordinary ACL changed roster generation")
	}
	delayed := entryRequestFor(t, s, entryBob, entryBob, 80, []string{entryBinding}, both)
	delayed.RequiredRosterEpoch = entryJSON(claimEpoch)
	assertExpired := func() {
		t.Helper()
		view, err := s.entryView()
		if err != nil {
			t.Fatal(err)
		}
		// A worker can refresh its CAS after its epoch has already expired.
		delayed.Expected = view.state
		before, err := s.revisions.load(entryBob)
		if err != nil {
			t.Fatal(err)
		}
		adds, removes, draws := len(a.added), len(a.removed), a.applies
		entryCall(t, s, "/reconcileEntryUser", delayed, "", 409)
		after, err := s.revisions.load(entryBob)
		if err != nil || before != after || len(a.added) != adds || len(a.removed) != removes || a.applies != draws {
			t.Fatal("expired recovery mutated membership or routing")
		}
	}
	entryCall(t, s, "/releaseEntryDrawing", nil, first.Expected, 409)
	entryCall(t, s, "/releaseEntryDrawing", nil, v.state, 200)
	after, e := s.entryView()
	if e != nil || after.state == v.state {
		t.Fatal("handback did not advance CAS")
	}
	entryCall(t, s, "/releaseEntryDrawing", nil, v.state, 409)
	entryCall(t, s, "/reconcileEntryUser", second, "", 409)
	entryCall(t, s, "/addUser", first.Add, "", 409)
	legacy := *first.Add
	legacy.UserID = "abcdef00-0000-4000-8000-000000000003"
	legacy.Credentials.XrayUUID = legacy.UserID
	entryCall(t, s, "/addUser", legacy, "", 200)
	assertExpired()
	rosterEpoch(t, s, false)
	claim := entryRequestFor(t, s, entryAlice, entryAlice, 15, []string{entryBinding}, both)
	entryCall(t, s, "/reconcileEntryUser", claim, "", 200)
	if rosterEpoch(t, s, true) == claimEpoch {
		t.Fatal("re-enrollment reused a prior generation")
	}
	assertExpired()
	for _, bad := range []json.RawMessage{json.RawMessage("null"), entryJSON(""), entryJSON("BAD")} {
		badRequest := delayed
		badRequest.RequiredRosterEpoch = bad
		entryCall(t, s, "/reconcileEntryUser", badRequest, "", 400)
	}
	// Simulate a process interruption after the drawing was taken but before
	// the final receipt. Only a confirmed newer removal permits handback.
	pending, _ := readStored(s.cfg.InboundsStorePath)
	pending.Entry.Phase = "pending"
	if err := writeStored(s.cfg.InboundsStorePath, pending); err != nil {
		t.Fatal(err)
	}
	v, e = s.entryView()
	if e != nil {
		t.Fatal(e)
	}
	entryCall(t, s, "/releaseEntryDrawing", nil, v.state, 503)
	entryCall(t, s, "/reconcileUser", map[string]any{"userId": entryAlice, "revision": 16}, "", 200)
	a.rules = testEntryRules(nil, []string{entryAlice})
	v, e = s.entryView()
	if e != nil {
		t.Fatal(e)
	}
	entryCall(t, s, "/releaseEntryDrawing", nil, v.state, 503)
	a.rules = both
	v, e = s.entryView()
	if e != nil {
		t.Fatal(e)
	}
	entryCall(t, s, "/releaseEntryDrawing", nil, v.state, 200)
}
