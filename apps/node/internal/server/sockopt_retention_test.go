package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type sockoptRetentionCore struct {
	retirementCore
}

func (*sockoptRetentionCore) RendersSockopt() bool { return true }

func TestXraySockoptRetentionFailureBlocksReceipt(t *testing.T) {
	adapter := &sockoptRetentionCore{retirementCore: retirementCore{
		fakeAdapter: fakeAdapter{name: "xray", engine: "xray"},
		failRetain:  true,
	}}
	server := newServerWith(t, adapter)
	inbound := inboundFor("xray", "xray")
	inbound.Port = 0
	inbound.Config = json.RawMessage(`{"tcpUserTimeout":3000}`)
	payload, err := json.Marshal(dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{inbound}})
	if err != nil {
		t.Fatal("marshal inbound push")
	}
	post := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		server.routes().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/applyInbounds", bytes.NewReader(payload)))
		return response
	}

	refused := post()
	if refused.Code != http.StatusServiceUnavailable {
		t.Fatal("retention failure was not refused")
	}
	var failure dto.ErrorResponse
	if json.Unmarshal(refused.Body.Bytes(), &failure) != nil || failure.Error != "ADAPTER_FAILED" {
		t.Fatal("retention failure did not return ADAPTER_FAILED")
	}
	if len(refused.Header().Values("X-IceSlab-Xray-Sockopt")) != 0 {
		t.Fatal("retention failure emitted a sockopt receipt")
	}
	if server.confirmed.Load() != nil || bytes.Contains(refused.Body.Bytes(), []byte("rosterReceipt")) || bytes.Contains(refused.Body.Bytes(), []byte("confirmedInboundIds")) {
		t.Fatal("retention failure emitted a roster confirmation")
	}

	adapter.failRetain = false
	accepted := post()
	if accepted.Code != http.StatusOK || !slices.Equal(accepted.Header().Values("X-IceSlab-Xray-Sockopt"), []string{"v1"}) {
		t.Fatal("successful retention did not emit exactly one sockopt receipt")
	}
	var ack dto.ApplyInboundsResponse
	if json.Unmarshal(accepted.Body.Bytes(), &ack) != nil || !ack.OK || ack.Applied != 1 || ack.Skipped != 0 {
		t.Fatal("successful retention returned an unexpected ACK")
	}
}
