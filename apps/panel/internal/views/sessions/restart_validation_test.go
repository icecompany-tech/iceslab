package sessions

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type countingRestarter struct{ calls int }

func (r *countingRestarter) Restart(context.Context, uuid.UUID, RestartInput) (RestartResult, error) {
	r.calls++
	return RestartResult{Restarted: true}, nil
}

func TestRestartValidationRejectsBeforeService(t *testing.T) {
	ticket := "0123456789abcdef0123456789abcdef0123456789abcdef"
	valid := `{"engine":"xray","scope":"all-xray-connections","ticket":"` + ticket + `","email":"qa@example.test","address":"127.0.0.1"}`
	tests := []struct {
		name string
		body string
		path string
	}{
		{name: "missing key", body: `{"engine":"xray","scope":"all-xray-connections","ticket":"` + ticket + `","address":"127.0.0.1"}`},
		{name: "extra key", body: valid[:len(valid)-1] + `,"extra":true}`},
		{name: "invalid uuid", body: valid, path: "not-a-uuid"},
		{name: "short ticket", body: `{"engine":"xray","scope":"all-xray-connections","ticket":"0123456789abcdef0123456789abcdef0123456789abcde","email":"qa@example.test","address":"127.0.0.1"}`},
		{name: "uppercase ticket", body: `{"engine":"xray","scope":"all-xray-connections","ticket":"0123456789abcdef0123456789abcdef0123456789ABCDEf","email":"qa@example.test","address":"127.0.0.1"}`},
		{name: "invalid ip", body: `{"engine":"xray","scope":"all-xray-connections","ticket":"` + ticket + `","email":"qa@example.test","address":"999.1.1.1"}`},
		{name: "invalid engine", body: `{"engine":"singbox","scope":"all-xray-connections","ticket":"` + ticket + `","email":"qa@example.test","address":"127.0.0.1"}`},
		{name: "invalid scope", body: `{"engine":"xray","scope":"node","ticket":"` + ticket + `","email":"qa@example.test","address":"127.0.0.1"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var restarter countingRestarter
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("sessions-validation", "test"))
			api.UseMiddleware(httpjson.ParseBody)
			Register(api, api, fakeSnapshot{}, &restarter)
			path := tc.path
			if path == "" {
				path = uuid.NewString()
			}
			req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+path+"/sessions/restart", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status=%d want=400", res.Code)
			}
			if restarter.calls != 0 {
				t.Fatalf("service calls=%d want 0", restarter.calls)
			}
		})
	}
}
