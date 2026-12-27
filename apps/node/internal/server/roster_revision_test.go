package server

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type rosterRevisionCore struct {
	confirmedRosterCore
	live map[string][]string
}

func (a *rosterRevisionCore) AddUserOn(u core.User, ids []string) error {
	a.live[u.UserID] = slices.Clone(ids)
	return nil
}

func (a *rosterRevisionCore) RemoveUser(id string) error {
	delete(a.live, id)
	return nil
}

func newRosterRevisionFixture(t *testing.T, store string, partial bool) (*Server, *rosterRevisionCore) {
	t.Helper()
	x := &rosterRevisionCore{
		confirmedRosterCore: confirmedRosterCore{scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}},
		live:                make(map[string][]string),
	}
	adapters := []core.CoreAdapter{x}
	if partial {
		adapters = append(adapters, &retirementCore{
			fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}, failRetain: true,
		})
	}
	s := newRevisionServer(t, store, adapters...)
	s.cfg.InboundsStorePath = store
	s.cfg.AWGAbsent = func() bool { return true }
	return s, x
}

func TestBulkRosterCannotReplayAfterRevisionedRevocation(t *testing.T) {
	requireDurableRevisionFS(t)
	recordFirewall(t)
	store := filepath.Join(t.TempDir(), "inbounds.json")
	s, x := newRosterRevisionFixture(t, store, true)
	a := inboundFor("xray", "xray")
	a.ID = "in1"
	b := a
	b.ID = "in2"
	push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{a, b}}
	receipt := func(s *Server) retirementReply {
		t.Helper()
		r := entryCall(t, s, "/applyInbounds", push, "", 503)
		var got retirementReply
		if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil || got.RosterReceipt == "" || !slices.Equal(got.ConfirmedInboundIDs, []string{"in1", "in2"}) {
			t.Fatal("expected a scoped receipt for the surviving Xray inbounds")
		}
		return got
	}
	original := receipt(s)
	wantRevision(t, s, revisionRequest(1, true), 200)
	if !slices.Equal(x.live[revisionTestID], []string{"in1", "in2"}) {
		t.Fatal("initial grant did not reach the adapter")
	}
	wantRevision(t, s, revisionRequest(2, false), 200)
	if _, present := x.live[revisionTestID]; present {
		t.Fatal("revocation did not reach the adapter")
	}
	ids := []string{"in1", "in2"}
	const legacy = "fedcba00-0000-4000-8000-000000000002"
	old := dto.AddUserRequest{UserID: strings.ToUpper(revisionTestID), Username: "sample",
		InboundIDs: &ids, Credentials: dto.ProtocolCredentials{XrayUUID: "synthetic-test-value"}}
	neighbor := dto.AddUserRequest{UserID: legacy, InboundIDs: &ids}
	batch := dto.AddUsersRequest{Users: []dto.AddUserRequest{old, neighbor}}
	scoped := func(v retirementReply) any {
		return map[string]any{"users": batch.Users, "onlyInboundIds": v.ConfirmedInboundIDs, "rosterReceipt": v.RosterReceipt}
	}
	checkRows := func(wbody []byte) {
		t.Helper()
		var got dto.AddUsersResponse
		if err := json.Unmarshal(wbody, &got); err != nil || len(got.Results) != 2 {
			t.Fatal("unexpected roster receipt")
		}
		if got.Results[0].OK || got.Results[0].Error != errMembershipRevisionRequired.Error() || !got.Results[1].OK {
			t.Fatal("expected per-user refusal alongside successful legacy delivery")
		}
	}
	entryCall(t, s, "/v2/addConfirmedUsers", scoped(original), "", 409)
	check := func(s *Server, x *rosterRevisionCore) {
		t.Helper()
		r := entryCall(t, s, "/addUsers", batch, "", 200)
		checkRows(r.Body.Bytes())
		r = entryCall(t, s, "/v2/addConfirmedUsers", scoped(receipt(s)), "", 200)
		checkRows(r.Body.Bytes())
		entryCall(t, s, "/addUser", old, "", 409)
		if len(x.live) != 1 || !slices.Equal(x.live[legacy], ids) {
			t.Fatal("a delayed grant changed the revoked scope or the ordinary user failed")
		}
	}
	check(s, x)
	restarted, fresh := newRosterRevisionFixture(t, store, true)
	check(restarted, fresh)
	wantRevision(t, restarted, revisionRequest(1, true), 409)
}

func TestFullRosterRestoresOnlyAnExactConfirmedRevision(t *testing.T) {
	requireDurableRevisionFS(t)
	store := filepath.Join(t.TempDir(), "inbounds.json")
	s, _ := newRosterRevisionFixture(t, store, false)
	req := scopedRevisionRequest(t, 3, "in2")
	wantRevision(t, s, req, 200)
	var command reconcileRequest
	var grant dto.AddUserRequest
	if json.Unmarshal([]byte(req), &command) != nil || json.Unmarshal(command.Add, &grant) != nil {
		t.Fatal("invalid synthetic command")
	}
	restarted, fresh := newRosterRevisionFixture(t, store, false)
	check := func(add dto.AddUserRequest, ok bool) {
		t.Helper()
		r := entryCall(t, restarted, "/addUsers", dto.AddUsersRequest{Users: []dto.AddUserRequest{add}}, "", 200)
		var result dto.AddUsersResponse
		if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil || len(result.Results) != 1 ||
			result.Results[0].OK != ok || !ok && result.Results[0].Error != errMembershipRevisionRequired.Error() {
			t.Fatal("wrong outcome from full roster recovery")
		}
	}
	wider := grant
	wider.InboundIDs = &[]string{"in1", "in2"}
	check(wider, false)
	broad := grant
	broad.InboundIDs = nil
	check(broad, false)
	if len(fresh.live) != 0 {
		t.Fatal("widened delivery installed a grant")
	}
	check(grant, true)
	if !slices.Equal(fresh.live[revisionTestID], []string{"in2"}) {
		t.Fatal("full roster did not rehydrate the identical confirmed scope")
	}
	wantRevision(t, restarted, revisionRequest(4, false), 200)
	check(grant, false)
	check(dto.AddUserRequest{UserID: revisionTestID, InboundIDs: &[]string{}}, true)
	if len(fresh.live) != 0 {
		t.Fatal("the revisioned removal was not preserved")
	}
}
