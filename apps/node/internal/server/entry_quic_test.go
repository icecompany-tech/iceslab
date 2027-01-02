package server

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestEntryProtectedQUICFullPush(t *testing.T) {
	requireDurableRevisionFS(t)
	block := entryJSON(map[string]any{"type": "field", "network": "udp", "port": 443, "outboundTag": "blocked"})
	partial := entryJSON(map[string]any{"type": "field", "network": "udp", "port": 443, "outboundTag": "blocked", "ip": []string{"192.0.2.2"}})
	plain := testEntryRules([]string{entryBob}, nil)
	guarded := append([]json.RawMessage{block}, plain...)
	makeReq := func(chain bool, rules []json.RawMessage) dto.ApplyInboundsRequest {
		req := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{{ID: entryBinding, Protocol: "xray", Config: json.RawMessage(`{"subprotocol":"vless"}`)}}}
		raw := entryJSON(map[string]any{"routingRules": rules})
		if chain {
			req.Chain = blockWithPort(26000, string(raw), `{"log":{"level":"warn"}}`)
		} else {
			req.Cascade = &dto.NodeCascade{Engine: "xray", Fragments: raw}
		}
		return req
	}
	// An older open entry can carry a direction without a final
	// user trap. Its global QUIC block must survive too.
	for _, source := range []bool{true, false} {
		for _, next := range []bool{true, false} {
			open := entryJSON(map[string]any{"type": "field", "vlessRoute": "1", "outboundTag": "cascade-link-out-d1-0"})
			for _, network := range []string{"udp", "tcp,udp", "udp,tcp", ""} {
				oldRule := map[string]any{"type": "field", "port": "443", "outboundTag": "blocked"}
				if network != "" {
					oldRule["network"] = network
				}
				oldBlock := entryJSON(oldRule)
				old := makeReq(source, []json.RawMessage{oldBlock, open})
				if preservesEntryTags(old, makeReq(next, []json.RawMessage{open})) || !preservesEntryTags(old, makeReq(next, []json.RawMessage{block, open})) || !preservesEntryTags(old, makeReq(next, []json.RawMessage{oldBlock, open})) {
					t.Fatal("lost protection or rejected equivalent old port on open entry")
				}
			}
			for _, other := range []json.RawMessage{partial, entryJSON(map[string]any{"type": "field", "port": 443, "network": "tcp", "outboundTag": "blocked"})} {
				if !preservesEntryTags(makeReq(source, []json.RawMessage{other, open}), makeReq(next, []json.RawMessage{open})) {
					t.Fatal("unrelated rule treated as global UDP block")
				}
			}
		}
	}
	for _, source := range []bool{false, true} {
		for _, released := range []bool{false, true} {
			xr := &entryPushRecorder{}
			xr.name, xr.engine, xr.running = "xray", "xray", true
			path := filepath.Join(t.TempDir(), "entry.json")
			s := serverWithStore(t, path, xr)
			st := storeFile{ApplyInboundsRequest: makeReq(source, guarded)}
			if released {
				st.Entry = &entryFence{Generation: 3, Revision: 4, Phase: "released", UserID: entryBob, Request: entryDigest("released")}
			}
			if err := writeStored(path, st); err != nil {
				t.Fatal(err)
			}
			for _, next := range []bool{true, false} {
				endpoint := "/applyInbounds"
				if next {
					endpoint = "/applyInboundsProfiled"
				}
				for _, rules := range [][]json.RawMessage{plain, {plain[0], block, plain[1]}, {partial, plain[0], plain[1]}} {
					req := makeReq(next, rules)
					w := httptest.NewRecorder()
					if _, ok := s.allowEntryPush(w, req); ok || w.Code != 409 {
						t.Fatalf("unprotected full push accepted source=%t next=%t released=%t", source, next, released)
					}
					entryCall(t, s, endpoint, req, "", 409)
					xr.requireUntouched(t)
					got, err := readStored(path)
					if err != nil || entryDigest(got) != entryDigest(st) {
						t.Fatal("refused update changed stored state")
					}
				}
				if _, ok := s.allowEntryPush(httptest.NewRecorder(), makeReq(next, guarded)); !ok {
					t.Fatal("compatible full push refused")
				}
			}
			if _, ok := s.allowEntryPush(httptest.NewRecorder(), dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{}}); !ok {
				t.Fatal("empty retirement refused")
			}
		}
	}
}

// Changing a squad is not a request to remove the entry's existing
// protection for UDP/443. Even a correctly digested update must preserve it.
func TestEntryProtectedQUIC(t *testing.T) {
	requireDurableRevisionFS(t)
	block := entryJSON(map[string]any{"type": "field", "network": "udp", "port": 443, "outboundTag": "blocked"})
	previous := testEntryRules([]string{entryBob}, nil)
	a := &entryStub{scopedAdapter: scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}, rules: append([]json.RawMessage{block}, previous...)}
	s := newServerWith(t, a)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	s.revisions = newUserRevisionStore(s.cfg.InboundsStorePath)
	s.accepted = map[string]core.CoreAdapter{entryBinding: a}
	s.owners = s.accepted
	req := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{{ID: entryBinding, Protocol: "xray"}}, Cascade: &dto.NodeCascade{Engine: "xray", Fragments: entryJSON(map[string]any{"inbounds": []any{}, "outbounds": []any{map[string]any{"tag": "cascade-link-out-d1-0"}}, "routingRules": a.rules})}}
	if err := writePushStore(s.cfg.InboundsStorePath, req); err != nil {
		t.Fatal(err)
	}
	base, err := s.entryView()
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.revisions.load(entryAlice)
	if err != nil {
		t.Fatal(err)
	}
	grant := testEntryRules([]string{entryBob, entryAlice}, nil)
	conditional := entryJSON(map[string]any{"type": "field", "network": "udp", "port": 443, "outboundTag": "blocked", "domain": []string{"example.test"}})
	for _, rules := range [][]json.RawMessage{
		grant,
		{grant[0], block, grant[1]},
		{conditional, grant[0], grant[1]},
		{block, block, grant[0], grant[1]},
	} {
		bad := entryRequestFor(t, s, entryAlice, entryAlice, 5, []string{entryBinding}, rules)
		entryCall(t, s, "/reconcileEntryUser", bad, "", 409)
		after, e := s.revisions.load(entryAlice)
		v, viewErr := s.entryView()
		if e != nil || viewErr != nil || after != before || v.state != base.state || a.applies != 0 || len(a.added) != 0 || len(a.on) != 0 || len(a.removed) != 0 {
			t.Fatal("refusal changed entry or membership")
		}
	}
	good := entryRequestFor(t, s, entryAlice, entryAlice, 5, []string{entryBinding}, append([]json.RawMessage{block}, grant...))
	entryCall(t, s, "/reconcileEntryUser", good, "", 200)
	if a.applies != 1 || len(a.on) != 1 || len(a.on[0]) != 1 || a.on[0][0] != entryBinding || len(a.added) != 0 || entryDigest(a.rules) != entryDigest(good.Drawing.RoutingRules) {
		t.Fatal("protected grant did not apply")
	}
	if !good.Drawing.closes(entryDrawing{RoutingRules: previous}) {
		t.Fatal("new QUIC protection refused")
	}
}
