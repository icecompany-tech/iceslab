package server

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestRevisionedGrantCannotWidenScopeOrSurviveNewerRevocation(t *testing.T) {
	requireDurableRevisionFS(t)
	const (
		privateXray = "private-xray"
		commonXray  = "common-xray"
		privateTUIC = "private-tuic"
	)
	store := filepath.Join(t.TempDir(), "inbounds.json")
	start := func() (*Server, *scopedAdapter, *scopedAdapter) {
		x := &scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
		tuic := &scopedAdapter{fakeAdapter: fakeAdapter{name: "tuic", engine: "singbox"}}
		s := newRevisionServer(t, store, x, tuic)
		s.accepted = map[string]core.CoreAdapter{privateXray: x, commonXray: x, privateTUIC: tuic}
		s.owners = s.accepted
		s.cfg.AWGAbsent = func() bool { return true }
		return s, x, tuic
	}
	request := func(revision int64, add *dto.AddUserRequest) reconcileRequest {
		q := reconcileRequest{UserID: revisionTestID, Revision: revision}
		if add != nil {
			q.Add = entryJSON(add)
		}
		return q
	}
	send := func(s *Server, q reconcileRequest, status int, code string) {
		t.Helper()
		w := entryCall(t, s, "/v2/reconcileUser", q, "", status)
		requireAWGMarker(t, w, status == 200)
		if code != "" {
			var got dto.ErrorResponse
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Error != code {
				t.Fatalf("revision %d: error %q, want %q", q.Revision, got.Error, code)
			}
		}
	}
	ids := []string{privateXray, privateTUIC}
	full := dto.AddUserRequest{
		UserID: revisionTestID, Username: "fixture", InboundIDs: &ids,
		Credentials: dto.ProtocolCredentials{XrayUUID: revisionTestID, TuicUUID: revisionTestID, TuicPassword: "fixture"},
	}
	partial := full
	partial.Credentials.TuicPassword = ""
	revoke := request(3, nil)

	s, x, tuic := start()
	send(s, request(1, &full), 200, "")
	if len(x.on) != 1 || !slices.Equal(x.on[0], []string{privateXray}) ||
		len(tuic.on) != 1 || !slices.Equal(tuic.on[0], []string{privateTUIC}) {
		t.Fatal("initial grant did not reach exactly the requested inbounds")
	}
	send(s, request(2, &partial), 503, "ADAPTER_FAILED")
	send(s, request(2, &full), 409, "REVISION_CONFLICT")
	if len(tuic.on) != 1 || !slices.Equal(tuic.removed, []string{revisionTestID}) ||
		len(x.on) != 2 || !slices.Equal(x.on[1], []string{privateXray}) || len(x.added)+len(tuic.added) != 0 {
		t.Fatal("incomplete credentials retained prior access or widened the sibling grant")
	}
	send(s, revoke, 200, "")
	if !slices.Equal(x.removed, []string{revisionTestID}) ||
		!slices.Equal(tuic.removed, []string{revisionTestID, revisionTestID}) {
		t.Fatal("absolute revocation did not reach both adapters")
	}

	restarted, x, tuic := start()
	send(restarted, request(1, &full), 409, "STALE_REVISION")
	send(restarted, request(2, &partial), 409, "STALE_REVISION")
	send(restarted, request(3, &full), 409, "REVISION_CONFLICT")
	if len(x.on)+len(tuic.on)+len(x.added)+len(tuic.added)+len(x.removed)+len(tuic.removed) != 0 {
		t.Fatal("rejected replay reached an adapter after restart")
	}
	send(restarted, revoke, 200, "")
	send(restarted, revoke, 200, "")
	if !slices.Equal(x.removed, []string{revisionTestID}) || !slices.Equal(tuic.removed, []string{revisionTestID}) {
		t.Fatal("revocation replay must repair the new process exactly once")
	}
}
