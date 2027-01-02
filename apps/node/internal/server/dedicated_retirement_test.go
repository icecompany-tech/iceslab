package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestOrdinaryRetirementRequiresConfirmedStop(t *testing.T) {
	requireDurableRevisionFS(t)
	for _, name := range []string{"xray", "hysteria"} {
		for _, failure := range []string{"idle", "retain"} {
			t.Run(name+"/"+failure, func(t *testing.T) {
				recordFirewall(t)
				a := &retirementCore{fakeAdapter: fakeAdapter{name: name, engine: name}}
				s := newServerWith(t, a)
				s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
				applyRetirementPush(t, s, []dto.InboundDto{inboundFor(name, name)}, http.StatusOK)
				a.failIdle, a.failRetain = failure == "idle", failure == "retain"
				out := httptest.NewRecorder()
				s.routes().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/applyInbounds", bytes.NewBufferString(`{"inbounds":[]}`)))
				var refusal dto.ErrorResponse
				if out.Code != http.StatusServiceUnavailable || json.Unmarshal(out.Body.Bytes(), &refusal) != nil || refusal.Error != "ADAPTER_FAILED" {
					t.Fatalf("unconfirmed retirement status %d, expected 503 ADAPTER_FAILED", out.Code)
				}
				if s.isIdle(a) || s.confirmed.Load() != nil {
					t.Fatal("unconfirmed stop reported idle or issued a partial roster receipt")
				}
				a.failIdle, a.failRetain = false, false
				applyRetirementPush(t, s, []dto.InboundDto{}, http.StatusOK)
				if !s.isIdle(a) || len(s.accepted) != 0 {
					t.Fatal("confirmed empty retry did not retire adapter")
				}
			})
		}
	}
}
