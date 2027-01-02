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

type updateHTTPFake struct{ err error }

func (f updateHTTPFake) Update(_ context.Context, _ uuid.UUID, in UpdateInput) (Binding, error) {
	if f.err != nil {
		return Binding{}, f.err
	}
	if !in.PublicHostSet || in.PublicHost != nil {
		return Binding{}, errors.New("parser did not preserve clear")
	}
	return Binding{ID: uuid.New(), ProfileID: uuid.New(), NodeID: uuid.New(), Port: 443, Transport: "tcp", Enabled: true}, nil
}

func TestRegisterUpdateBindingHTTP(t *testing.T) {
	id := uuid.New()
	for _, tc := range []struct {
		name   string
		body   string
		err    error
		status int
		code   string
	}{
		{name: "success", body: `{"publicHost":null}`, status: http.StatusOK},
		{name: "invalid", body: `{"enabled":null}`, status: http.StatusBadRequest, code: "VALIDATION_ERROR"},
		{name: "missing", body: `{}`, err: ErrNoRow, status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "adapter", body: `{}`, err: &hostcreate.Refusal{Status: http.StatusConflict, Body: map[string]any{"error": "ADAPTER_SLOT_TAKEN", "message": "slot"}}, status: http.StatusConflict, code: "ADAPTER_SLOT_TAKEN"},
		{name: "core", body: `{}`, err: &fleet.CoreGateError{Body: map[string]any{"error": "CORE_NOT_ON_NODE", "message": "core"}}, status: http.StatusConflict, code: "CORE_NOT_ON_NODE"},
		{name: "AWG port listener", body: "{}", err: awgListenerBindingHTTPRefusal(), status: http.StatusConflict, code: "PORT_IN_USE"},
		{name: "internal", body: `{}`, err: errors.New("secret detail"), status: http.StatusInternalServerError, code: "INTERNAL_ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("binding-update", "test"))
			api.UseMiddleware(httpjson.ParseBody)
			fake := updateHTTPFake{err: tc.err}
			if tc.name != "success" {
				fake = updateHTTPFake{err: tc.err}
			}
			RegisterUpdate(api, fake)
			req := httptest.NewRequest(http.MethodPut, "/api/bindings/"+id.String(), bytes.NewBufferString(tc.body))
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
