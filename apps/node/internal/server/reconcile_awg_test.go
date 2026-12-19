package server

import (
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type revisionPeerDevice struct {
	scopedAdapter
	// Simulate an accepted cache before the kernel takes the peer update.
	cache, live []string
	refuse      bool
	writes      int
}

func (a *revisionPeerDevice) SetUserAccess(_ core.User, ids []string, recover bool) error {
	if slices.Equal(a.cache, ids) && !recover {
		return nil
	}
	a.cache = slices.Clone(ids)
	a.writes++
	if a.refuse {
		return errors.New("device refused to sync")
	}
	a.live = slices.Clone(ids)
	return nil
}
func (*revisionPeerDevice) CoversAWGSelection(ids []string, want1, want3 bool) bool {
	var expected []string
	if want1 {
		expected = append(expected, "in1")
	}
	if want3 {
		expected = append(expected, "in2")
	}
	return slices.Equal(expected, ids)
}

func (a *revisionPeerDevice) UserAccessMatches(_ core.User, ids []string) bool {
	return slices.Equal(a.live, ids)
}

func requireAWGMarker(t *testing.T, w *httptest.ResponseRecorder, want bool) {
	t.Helper()
	vals := w.Result().Header.Values("X-IceSlab-AWG-Check")
	if want && !slices.Equal(vals, []string{"1"}) || !want && len(vals) != 0 {
		t.Fatalf("HTTP %d marker %q, want proven=%t", w.Code, vals, want)
	}
}

func TestWireGuardMarkerWithoutAdapter(t *testing.T) {
	requireDurableRevisionFS(t)
	x := &scopedAdapter{fakeAdapter: fakeAdapter{name: "xray"}}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), x, core.NewAbsent("amneziawg", "amneziawg"))
	call := func(path, body string, code int, marked bool) {
		t.Helper()
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
		if w.Code != code {
			t.Fatalf("HTTP %d, want %d", w.Code, code)
		}
		requireAWGMarker(t, w, marked)
	}
	call("/v2/reconcileUser", revisionRequest(1, true), 503, false)
	if len(x.added) != 0 || len(x.removed) != 0 {
		t.Fatal("unproven v2 changed membership")
	}
	call("/reconcileUser", revisionRequest(1, true), 200, false)
	s.cfg.AWGAbsent = func() bool { return true }
	call("/v2/reconcileUser", revisionRequest(1, true), 200, true)
	call("/reconcileUser", revisionRequest(2, false), 200, true)
	call("/v2/reconcileUser", revisionRequest(2, false), 200, true)
	withIP := strings.Replace(revisionRequest(3, true), `"xrayUuid":`, `"amneziawgAllowedIp":"10.0.0.2","xrayUuid":`, 1)
	call("/v2/reconcileUser", withIP, 503, false)
	var reads int
	s.cfg.AWGAbsent = func() bool { reads++; return reads == 1 }
	call("/v2/reconcileUser", revisionRequest(3, false), 503, false)
	s.cfg.AWGAbsent = func() bool { return true }
	call("/v2/reconcileUser", revisionRequest(3, false), 200, true)
}

func TestWireGuardReceiptRechecksKernelAndRetriesPendingRevocation(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &revisionPeerDevice{scopedAdapter: scopedAdapter{fakeAdapter: fakeAdapter{name: "amneziawg"}}}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), a)
	grant := func(n int, inbounds ...string) string {
		creds := dto.ProtocolCredentials{AmneziaWGPublicKey: "synthetic"}
		if slices.Contains(inbounds, "in1") {
			creds.AmneziaWGAllowedIP = "10.66.66.2"
		}
		if slices.Contains(inbounds, "in2") {
			creds.AmneziaWGAllowedIP3 = "10.67.67.2"
		}
		return string(entryJSON(map[string]any{"userId": revisionTestID, "revision": n, "add": dto.AddUserRequest{
			UserID: revisionTestID, InboundIDs: &inbounds, Credentials: creds,
		}}))
	}
	check := func(path, body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("HTTP %d, want %d", w.Code, want)
		}
		requireAWGMarker(t, w, want == 200)
	}
	a.refuse = true
	check("/v2/reconcileUser", grant(1, "in1"), 503)
	if len(a.live) != 0 {
		t.Fatal("rejected grant reached the device")
	}
	a.refuse = false
	check("/v2/reconcileUser", grant(1, "in1"), 200)
	count := a.writes
	wrong3 := strings.Replace(grant(2, "in1"), `"amneziawgPublicKey":`, `"amneziawgAllowedIp3":"10.67.67.2","amneziawgPublicKey":`, 1)
	check("/reconcileUser", wrong3, 503)
	// The same ID was repurposed to Xray after a valid AWG receipt.
	s.accepted["in1"] = &fakeAdapter{name: "xray"}
	check("/v2/reconcileUser", grant(1, "in1"), 503)
	s.accepted["in1"] = a
	check("/reconcileUser", grant(1, "in1"), 200)
	if a.writes != count {
		t.Fatal("matching receipt unnecessarily rewrote the peers")
	}
	a.live = nil
	wantRevision(t, s, grant(1, "in1"), 503)
	wantRevision(t, s, grant(1, "in1"), 200)
	a.refuse = true
	wantRevision(t, s, grant(2, "in2"), 503)
	if !slices.Equal(a.live, []string{"in1"}) {
		t.Fatal("lost the last applied scope")
	}
	a.refuse = false
	wantRevision(t, s, grant(3, "in2"), 200)
	if !slices.Equal(a.live, []string{"in2"}) {
		t.Fatal("newer revision did not recover the missing update")
	}
	a.refuse = true
	check("/reconcileUser", revisionRequest(4, false), 503)
	a.refuse = false
	check("/v2/reconcileUser", revisionRequest(4, false), 200)
	check("/reconcileUser", revisionRequest(4, false), 200)
	a.live = []string{"in2"}
	wantRevision(t, s, revisionRequest(4, false), 503)
	wantRevision(t, s, revisionRequest(4, false), 200)
	if len(a.live) != 0 {
		t.Fatal("returned success before removing peer")
	}
	wantRevision(t, s, grant(3, "in2"), 409)
}
