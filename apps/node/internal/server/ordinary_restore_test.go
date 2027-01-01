package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestOrdinaryRetirementNeedsExplicitIntent(t *testing.T) {
	requireDurableRevisionFS(t)
	recordFirewall(t)
	a := &retirementCore{fakeAdapter: fakeAdapter{name: "hysteria", engine: "hysteria"}}
	s := newServerWith(t, a)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	// A rejected first inbound also produces an empty accepted set. There
	// was no instruction to shut down another independently managed unit.
	push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{inboundFor("hysteria", "hysteria")}}
	outcome := pushOutcome{failed: 1, refused: map[int]bool{0: true}}
	if _, after, err := s.persistAccepted(push, &outcome); err != nil || len(after) != 0 {
		t.Fatal("prepare empty accepted store")
	}
	s.restoreFromStore(t.Context())
	if a.idles != 0 {
		t.Fatal("empty accepted subset was treated as an explicit stop")
	}
}

func TestOrdinaryRetirementReplaysEmptyStore(t *testing.T) {
	requireDurableRevisionFS(t)
	for _, refused := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "inbounds.json")
		makeNode := func() (*Server, *retirementCore) {
			a := &retirementCore{fakeAdapter: fakeAdapter{name: "hysteria", engine: "hysteria"}}
			s := newServerWith(t, a)
			s.cfg.InboundsStorePath = path
			return s, a
		}
		recordFirewall(t)
		first, core := makeNode()
		first.restoreFromStore(t.Context())
		if core.idles != 0 {
			t.Fatal("no stored push must leave the installation alone")
		}
		applyRetirementPush(t, first, []dto.InboundDto{inboundFor("hysteria", "hysteria")}, http.StatusOK)
		core.failIdle = refused
		status := http.StatusOK
		if refused {
			status = http.StatusServiceUnavailable
		}
		out := httptest.NewRecorder()
		first.routes().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/applyInbounds", strings.NewReader(`{"inbounds":[]}`)))
		if out.Code != status {
			t.Fatalf("unexpected stop status %d", out.Code)
		}
		second, restarted := makeNode()
		second.restoreFromStore(t.Context())
		if restarted.idles != 1 || !second.isIdle(restarted) || len(second.accepted) != 0 {
			t.Fatalf("stored empty push did not stop the unit at restart, refused=%t", refused)
		}
	}
}
