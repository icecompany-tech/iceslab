package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type confirmedRosterCore struct{ scopedAdapter }

func (*confirmedRosterCore) RetainInbounds([]string) error { return nil }

func TestMultipleAdapterFailuresDoNotIssueRosterReceipt(t *testing.T) {
	requireDurableRevisionFS(t)
	for _, name := range []string{"idle", "retain"} {
		t.Run(name, func(t *testing.T) {
			x := &confirmedRosterCore{scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}}
			wg := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}, failRetain: true}
			other := &retirementCore{fakeAdapter: fakeAdapter{name: "hysteria", engine: "hysteria"}, failIdle: name == "idle", failRetain: name == "retain"}
			s := newServerWith(t, x, wg, other)
			s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
			applyRetirementPush(t, s, []dto.InboundDto{inboundFor("xray", "xray")}, 503)
			if s.confirmed.Load() != nil {
				t.Fatal("receipt issued after two adapter failures")
			}
		})
	}
}

func TestConfirmedRosterServesOnlyAcceptedNeighbors(t *testing.T) {
	requireDurableRevisionFS(t)
	x := &confirmedRosterCore{scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}}
	wg := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}, failRetain: true}
	s := newServerWith(t, x, wg)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	x1 := inboundFor("xray", "xray")
	x2 := x1
	x2.ID = "other-xray"
	aw := inboundFor("amneziawg", "amneziawg")
	push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{x1, aw, x2}}
	post := func(path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRecorder()
		s.routes().ServeHTTP(r, httptest.NewRequest("POST", path, bytes.NewReader(data)))
		if r.Code != status {
			t.Fatalf("%s: status %d, want %d", path, r.Code, status)
		}
		return r
	}
	receipt := func() retirementReply {
		t.Helper()
		var out retirementReply
		if err := json.Unmarshal(post("/applyInbounds", push, 503).Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := receipt()
	if out.RosterReceipt == "" || !slices.Equal(out.ConfirmedInboundIDs, []string{x2.ID, x1.ID}) {
		t.Fatalf("confirmed bindings %v", out.ConfirmedInboundIDs)
	}
	grant, empty, wrong := []string{x2.ID}, []string{}, []string{aw.ID}
	users := []dto.AddUserRequest{{UserID: "grant", InboundIDs: &grant}, {UserID: "remove", InboundIDs: &empty}}
	body := map[string]any{"rosterReceipt": out.RosterReceipt, "onlyInboundIds": out.ConfirmedInboundIDs, "users": users}
	const path = "/v2/addConfirmedUsers"
	body["users"] = append(slices.Clone(users), dto.AddUserRequest{UserID: "outside", InboundIDs: &wrong})
	post(path, body, 400)
	body["users"] = users
	body["onlyInboundIds"] = grant
	post(path, body, 409)
	if len(x.on) != 0 || len(x.removed) != 0 {
		t.Fatal("invalid batch changed users")
	}
	body["onlyInboundIds"] = out.ConfirmedInboundIDs
	post(path, body, 200)
	if len(x.on) != 1 || !slices.Equal(x.on[0], grant) || !slices.Equal(x.removed, []string{"remove"}) || len(wg.added) != 0 || len(wg.removed) != 0 {
		t.Fatal("wrong adapter or bindings updated")
	}
	replacement := receipt()
	post(path, body, 409)
	body["rosterReceipt"] = replacement.RosterReceipt
	post("/removeUser", dto.RemoveUserRequest{UserID: "remove"}, 200)
	post(path, body, 409)
	if len(x.on) != 1 {
		t.Fatal("stale batch changed membership")
	}
	x.failOnApply = "test listener refusal"
	noSibling := receipt()
	if noSibling.RosterReceipt != "" || len(noSibling.ConfirmedInboundIDs) != 0 {
		t.Fatal("failed neighbor issued roster receipt")
	}
}
