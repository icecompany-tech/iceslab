package bindings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type createHTTPFake struct {
	err error
}

func (f createHTTPFake) Create(_ context.Context, _ CreateInput) (Binding, error) {
	if f.err != nil {
		return Binding{}, f.err
	}
	return Binding{ID: uuid.New(), ProfileID: uuid.New(), NodeID: uuid.New(), Port: 443, Transport: "tcp", Enabled: true}, nil
}

func TestRegisterCreateBindingHTTP(t *testing.T) {
	profile, node := uuid.New(), uuid.New()
	payload := `{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443}`
	for _, tc := range []struct {
		name   string
		body   string
		err    error
		status int
		code   string
	}{
		{name: "success", body: payload, status: http.StatusCreated},
		{name: "invalid", body: `{"profileId":"bad"}`, status: http.StatusBadRequest, code: "VALIDATION_ERROR"},
		{name: "profile missing", body: payload, err: ErrProfileNotFound, status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "conflict", body: payload, err: &PortConflict{Port: 443, Transport: "tcp", Name: "old"}, status: http.StatusConflict, code: "PORT_TAKEN_PROFILE"},
		{name: "singbox family", body: payload, err: &hostcreate.Refusal{Status: http.StatusBadRequest, Body: map[string]any{"error": "SINGBOX_XRAY_FAMILY", "message": "bad profile"}}, status: http.StatusBadRequest, code: "SINGBOX_XRAY_FAMILY"},
		{name: "awg overlap", body: payload, err: &hostcreate.Refusal{Status: http.StatusConflict, Body: map[string]any{"error": "AWG_SUBNET_OVERLAP", "message": "overlap"}}, status: http.StatusConflict, code: "AWG_SUBNET_OVERLAP"},
		{name: "adapter slot", body: payload, err: &hostcreate.Refusal{Status: http.StatusConflict, Body: map[string]any{"error": "ADAPTER_SLOT_TAKEN", "message": "slot"}}, status: http.StatusConflict, code: "ADAPTER_SLOT_TAKEN"},
		{name: "mieru mtu", body: payload, err: &hostcreate.Refusal{Status: http.StatusConflict, Body: map[string]any{"error": "MIERU_MTU_MISMATCH", "message": "mtu"}}, status: http.StatusConflict, code: "MIERU_MTU_MISMATCH"},
		{name: "core gate", body: payload, err: &fleet.CoreGateError{Body: map[string]any{"error": "CORE_NOT_ON_NODE", "message": "core"}}, status: http.StatusConflict, code: "CORE_NOT_ON_NODE"},
		{name: "AWG port listener", body: payload, err: awgListenerBindingHTTPRefusal(), status: http.StatusConflict, code: "PORT_IN_USE"},
		{name: "internal", body: payload, err: errors.New("secret detail"), status: http.StatusInternalServerError, code: "INTERNAL_ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("binding-create", "test"))
			api.UseMiddleware(httpjson.ParseBody)
			RegisterCreate(api, createHTTPFake{err: tc.err})
			req := httptest.NewRequest(http.MethodPost, "/api/bindings", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
			}
			if tc.code != "" {
				var got map[string]any
				if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if got["error"] != tc.code || strings.Contains(res.Body.String(), "secret detail") {
					t.Fatalf("body=%v", got)
				}
			}
		})
	}
}
