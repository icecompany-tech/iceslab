package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type heartbeatStatusFake struct {
	status string
	err    error
	token  string
	calls  int
}

func (f *heartbeatStatusFake) HeartbeatStatus(_ context.Context, token string) (uuid.UUID, string, error) {
	f.calls++
	f.token = token
	return uuid.New(), f.status, f.err
}

func TestHeartbeatHTTPMappingAndNoStore(t *testing.T) {
	secret := strings.Repeat("private-token", 8)
	for _, tc := range []struct {
		name   string
		auth   string
		status string
		err    error
		code   int
		error  string
	}{
		{name: "missing", code: http.StatusUnauthorized, error: "MISSING_BEARER"},
		{name: "invalid", auth: "Bearer " + secret, status: "invalid", code: http.StatusUnauthorized, error: "INVALID_TOKEN"},
		{name: "active", auth: "Bearer active", status: "active", code: http.StatusOK},
		{name: "disabled", auth: "Bearer disabled", status: "disabled", code: http.StatusOK},
		{name: "gone", auth: "Bearer gone", status: "gone", code: http.StatusGone, error: "GONE"},
		{name: "internal", auth: "Bearer internal", err: errors.New("private database detail"), code: http.StatusInternalServerError, error: "INTERNAL_ERROR"},
		{name: "unknown status", auth: "Bearer unknown", status: "unexpected", code: http.StatusInternalServerError, error: "INTERNAL_ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &heartbeatStatusFake{status: tc.status, err: tc.err}
			req := httptest.NewRequest(http.MethodGet, "/api/internal/nodes/me/status", nil)
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			rec := httptest.NewRecorder()
			newHeartbeatHTTP(fake).ServeHTTP(rec, req)
			if rec.Code != tc.code || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d cache-control=%q", rec.Code, rec.Header().Get("Cache-Control"))
			}
			if strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), "private database detail") {
				t.Fatal("heartbeat response reflected private input")
			}
			if tc.error != "" {
				var body map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != tc.error {
					t.Fatalf("body=%s", rec.Body.String())
				}
			} else {
				var body map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["status"] != tc.status {
					t.Fatalf("body=%s", rec.Body.String())
				}
			}
			if tc.auth == "" && fake.calls != 0 {
				t.Fatal("missing bearer reached status reader")
			}
			if tc.auth != "" && fake.token != strings.TrimSpace(strings.TrimPrefix(tc.auth, "Bearer ")) {
				t.Fatal("bearer token was not passed as a trimmed opaque value")
			}
		})
	}
}
