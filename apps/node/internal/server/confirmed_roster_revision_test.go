package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type confirmedReplayCore struct {
	*rosterRevisionCore
	writes int
	fail   bool
}

func (a *confirmedReplayCore) AddUserOn(u core.User, ids []string) error {
	a.writes++
	if err := a.rosterRevisionCore.AddUserOn(u, ids); err != nil {
		return err
	}
	if a.fail {
		return errors.New("synthetic failed live write after caching")
	}
	return nil
}

func TestConfirmedRosterRestoresOnlyTheFullRevisionedGrant(t *testing.T) {
	requireDurableRevisionFS(t)
	recordFirewall(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	start := func() (*Server, *confirmedReplayCore, *rosterRevisionCore, *retirementCore) {
		x := &confirmedReplayCore{rosterRevisionCore: &rosterRevisionCore{
			confirmedRosterCore: confirmedRosterCore{scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}},
			live:                make(map[string][]string),
		}}
		other := &rosterRevisionCore{
			confirmedRosterCore: confirmedRosterCore{scopedAdapter{fakeAdapter: fakeAdapter{name: "hysteria", engine: "hysteria"}}},
			live:                make(map[string][]string),
		}
		wg := &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}, failRetain: true}
		s := newRevisionServer(t, path, x, other, wg)
		s.cfg.InboundsStorePath = path
		return s, x, other, wg
	}
	a := inboundFor("xray", "xray")
	a.ID = "in1"
	b, extra := a, a
	b.ID, extra.ID = "in2", "extra"
	h := inboundFor("hysteria", "hysteria")
	h.ID = "hy"
	push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{a, b, extra, h}}
	receipt := func(s *Server) retirementReply {
		t.Helper()
		r := entryCall(t, s, "/applyInbounds", push, "", 503)
		var got retirementReply
		if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil || got.RosterReceipt == "" ||
			!slices.Equal(got.ConfirmedInboundIDs, []string{"extra", "hy", "in1", "in2"}) {
			t.Fatal("expected an exact receipt excluding the failed AWG adapter")
		}
		return got
	}
	first, _, _, _ := start()
	old := receipt(first)
	request := scopedRevisionRequest(t, 5, "in1", "in2")
	var command reconcileRequest
	var grant dto.AddUserRequest
	if json.Unmarshal([]byte(request), &command) != nil || json.Unmarshal(command.Add, &grant) != nil {
		t.Fatal("invalid synthetic grant")
	}
	publicKey := [32]byte{1}
	grant.Credentials.AmneziaWGPublicKey = base64.StdEncoding.EncodeToString(publicKey[:])
	command.Add = entryJSON(grant)
	wantRevision(t, first, string(entryJSON(command)), 200)

	s, x, other, wg := start()
	fresh := receipt(s)
	if fresh.RosterReceipt == old.RosterReceipt {
		t.Fatal("receipt survived restart")
	}
	// Other adapters are deliberately observable even for an attempted remove.
	other.live[revisionTestID] = []string{"unchanged"}
	removed := len(wg.removed)
	original, err := s.revisions.load(revisionTestID)
	if err != nil || original.AppliedBy == "" || original.AppliedBy == s.revisions.epoch {
		t.Fatal("expected a confirmed grant from the previous process")
	}
	post := func(r retirementReply, u dto.AddUserRequest, status int) *dto.AddUsersResult {
		t.Helper()
		body := map[string]any{
			"users": []dto.AddUserRequest{u}, "onlyInboundIds": r.ConfirmedInboundIDs, "rosterReceipt": r.RosterReceipt,
		}
		res := entryCall(t, s, "/v2/addConfirmedUsers", body, "", status)
		if status != 200 {
			return nil
		}
		var out dto.AddUsersResponse
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || len(out.Results) != 1 ||
			out.Results[0].UserID != revisionTestID {
			t.Fatal("unexpected partial roster result")
		}
		return &out.Results[0]
	}
	refuse := func(row dto.AddUserRequest) {
		t.Helper()
		if got := post(fresh, row, 200); got.OK || got.Error != errMembershipRevisionRequired.Error() {
			t.Fatal("insufficient evidence accepted for a revisioned user")
		}
	}
	post(old, grant, 409)
	missing := grant
	missing.InboundIDs = nil
	post(fresh, missing, 400)
	for _, ids := range [][]string{{}, {"in1"}, {"in1", "in2", "extra"}, {"in1", "in1", "in2"}} {
		row := grant
		row.InboundIDs = &ids
		refuse(row)
	}
	changed := grant
	changed.Credentials.XrayUUID = "another-synthetic-credential"
	refuse(changed)
	publicKey[0] = 2
	for _, test := range []struct{ name, key string }{
		{"removed", ""},
		{"changed", base64.StdEncoding.EncodeToString(publicKey[:])},
	} {
		row := grant
		row.Credentials.AmneziaWGPublicKey = test.key
		if got := post(fresh, row, 200); got.OK || got.Error != errMembershipRevisionRequired.Error() || x.writes != 0 {
			t.Fatalf("%s public key unexpectedly admitted the Xray grant", test.name)
		}
	}
	owner := s.owners["in2"]
	s.owners["in2"] = other
	refuse(grant)
	s.owners["in2"] = owner
	for _, current := range []userRevision{
		{Revision: original.Revision, Digest: original.Digest},
		{Revision: original.Revision, Digest: original.Digest, AppliedBy: original.AppliedBy, AccountingOnly: true},
	} {
		if err := s.revisions.save(revisionTestID, current); err != nil {
			t.Fatal(err)
		}
		refuse(grant)
	}
	if err := s.revisions.save(revisionTestID, original); err != nil {
		t.Fatal(err)
	}
	if x.writes != 0 || !slices.Equal(other.live[revisionTestID], []string{"unchanged"}) || len(wg.removed) != removed {
		t.Fatal("a refused row reached an adapter")
	}

	reordered := grant
	reordered.InboundIDs = &[]string{"in2", "in1"}
	if got := post(fresh, reordered, 200); !got.OK || got.Error != "" {
		t.Fatal("the exact grant was not restored")
	}
	after, err := s.revisions.load(revisionTestID)
	if err != nil || after != original || !slices.Equal(x.live[revisionTestID], []string{"in1", "in2"}) ||
		!slices.Equal(other.live[revisionTestID], []string{"unchanged"}) || len(wg.removed) != removed {
		t.Fatal("bounded repair changed the full receipt or an unrelated adapter")
	}

	x.fail = true
	if got := post(fresh, grant, 200); got.OK || got.Error != "confirmed adapter refused roster update" {
		t.Fatal("a failed live update was acknowledged")
	}
	after, err = s.revisions.load(revisionTestID)
	if err != nil || after.AppliedBy != "" || after.Revision != original.Revision || after.Digest != original.Digest {
		t.Fatal("a failed live update did not leave the revision pending")
	}
	x.fail = false
	writes := x.writes
	refuse(grant)
	if x.writes != writes {
		t.Fatal("a pending revision reused the adapter cache")
	}
}
