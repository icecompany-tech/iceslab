package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type sockoptTestAdapter struct {
	fakeAdapter
	renders bool
}

func (a *sockoptTestAdapter) RendersSockopt() bool { return a.renders }

func TestApplyInboundsXraySockoptReceipt(t *testing.T) {
	xray := inboundFor("xray", "")
	xray.Config = json.RawMessage(`{"network":"xhttp"}`)
	secondXray := inboundFor("vless", "xray")
	hysteria := inboundFor("hysteria", "")
	// Synthetic pushes must not touch firewall rules.
	xray.Port, secondXray.Port, hysteria.Port = 0, 0, 0
	renderer := &sockoptTestAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}, renders: true}
	hys := &fakeAdapter{name: "hysteria", engine: "hysteria"}
	for _, tc := range []struct {
		name     string
		inbounds []dto.InboundDto
		adapters []core.CoreAdapter
		status   int
		skipped  int
		receipt  []string
	}{
		{"complete", []dto.InboundDto{xray, hysteria}, []core.CoreAdapter{renderer, hys}, http.StatusOK, 0, []string{"v1"}},
		{"no-Xray", []dto.InboundDto{hysteria}, []core.CoreAdapter{renderer, hys}, http.StatusOK, 0, nil},
		{"no-inbounds", []dto.InboundDto{}, []core.CoreAdapter{renderer}, http.StatusOK, 0, nil},
		{"legacy-Xray", []dto.InboundDto{xray}, []core.CoreAdapter{&fakeAdapter{name: "xray", engine: "xray"}}, http.StatusOK, 0, nil},
		{"renderer-declines", []dto.InboundDto{xray, secondXray}, []core.CoreAdapter{
			renderer, &sockoptTestAdapter{fakeAdapter: fakeAdapter{name: "vless", engine: "xray"}},
		}, http.StatusOK, 0, nil},
		{"Xray-skipped", []dto.InboundDto{xray, secondXray}, []core.CoreAdapter{renderer}, http.StatusOK, 1, nil},
		{"other-skipped", []dto.InboundDto{xray, hysteria}, []core.CoreAdapter{renderer}, http.StatusOK, 1, nil},
		{"apply-fails", []dto.InboundDto{xray, secondXray}, []core.CoreAdapter{
			renderer, &sockoptTestAdapter{fakeAdapter: fakeAdapter{name: "vless", engine: "xray", failOnApply: "invalid config"}, renders: true},
		}, http.StatusInternalServerError, 0, nil},
		{"AWG-retirement-pending", []dto.InboundDto{xray}, []core.CoreAdapter{
			renderer, &retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}, failRetain: true},
		}, http.StatusServiceUnavailable, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServerWith(t, tc.adapters...)
			body, err := json.Marshal(dto.ApplyInboundsRequest{Inbounds: tc.inbounds})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/applyInbounds", bytes.NewReader(body))
			response := httptest.NewRecorder()
			s.routes().ServeHTTP(response, req)

			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d", response.Code, tc.status)
			}
			if response.Code == http.StatusOK {
				var ack dto.ApplyInboundsResponse
				if err := json.Unmarshal(response.Body.Bytes(), &ack); err != nil || !ack.OK ||
					ack.Applied != len(tc.inbounds)-tc.skipped || ack.Skipped != tc.skipped {
					t.Fatalf("unexpected apply result: %+v, decode error: %v", ack, err)
				}
			}
			if got := response.Header().Values("X-IceSlab-Xray-Sockopt"); !slices.Equal(got, tc.receipt) {
				t.Errorf("receipt = %v, want %v", got, tc.receipt)
			}
		})
	}
}
