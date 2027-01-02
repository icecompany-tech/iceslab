package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func TestGRERenewalHealthMatchesApplyCapability(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		configured, compatible    bool
		control, drawing, wantGRE bool
		multiProtocol, wantMulti  bool
	}{
		{name: "disabled"},
		{name: "incompatible", configured: true, control: true, drawing: true},
		{name: "missing control", configured: true, compatible: true, drawing: true},
		{name: "missing drawing", configured: true, compatible: true, control: true, multiProtocol: true},
		{name: "ready", configured: true, compatible: true, control: true, drawing: true, wantGRE: true},
		{name: "all profiles checked", configured: true, compatible: true, control: true, drawing: true, wantGRE: true, multiProtocol: true, wantMulti: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := New(Config{Logger: slog.New(slog.DiscardHandler), Payload: &payload.Payload{}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.configured {
				s.cfg.GRE = &GREStartup{compatible: tc.compatible, multiProtocol: tc.multiProtocol}
			}
			if tc.control {
				s.greControl = http.NotFoundHandler()
			}
			if tc.drawing {
				s.greAuthorize = func(context.Context, dto.ApplyInboundsRequest) (greDrawingLease, error) {
					return greDrawingLease{}, nil
				}
			}
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
			var health map[string]json.RawMessage
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &health) != nil {
				t.Fatal("unexpected health response")
			}
			for _, key := range []string{"greTunnelV1", "greApplyV1", "greRenewalV1"} {
				value, present := health[key]
				if present != tc.wantGRE || present && string(value) != "true" {
					t.Errorf("%s present=%v value=%q, want true field=%v", key, present, value, tc.wantGRE)
				}
			}
			if value, present := health["greMultiProtocolV1"]; present != tc.wantMulti || present && string(value) != "true" {
				t.Errorf("greMultiProtocolV1 present=%v value=%q, want true field=%v", present, value, tc.wantMulti)
			}
		})
	}
}
