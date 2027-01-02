package app

import (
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

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
)

type profileDeleteFake struct {
	err error
	got uuid.UUID
}

func (f *profileDeleteFake) Delete(_ context.Context, id uuid.UUID) error {
	f.got = id
	return f.err
}

func TestRegisterDeleteProfileHTTP(t *testing.T) {
	id := uuid.New()
	for _, tc := range []struct {
		name       string
		path       string
		err        error
		status     int
		wantError  string
		wantCalled bool
	}{
		{name: "success", path: "/api/profiles/" + id.String(), status: http.StatusNoContent, wantCalled: true},
		{name: "invalid id", path: "/api/profiles/not-a-uuid", status: http.StatusBadRequest},
		{name: "missing", path: "/api/profiles/" + id.String(), err: profilecreate.ErrProfileNotFound, status: http.StatusNotFound, wantError: "NOT_FOUND", wantCalled: true},
		{name: "internal", path: "/api/profiles/" + id.String(), err: errors.New("secret backend detail"), status: http.StatusInternalServerError, wantError: "INTERNAL_ERROR", wantCalled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("profile-delete", "test"))
			fake := &profileDeleteFake{err: tc.err}
			registerDeleteProfile(api, fake)
			req := httptest.NewRequest(http.MethodDelete, tc.path, nil)
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
			}
			if (fake.got != uuid.Nil) != tc.wantCalled {
				t.Fatalf("called=%v want=%v", fake.got != uuid.Nil, tc.wantCalled)
			}
			if tc.wantError != "" {
				var body map[string]any
				if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body["error"] != tc.wantError {
					t.Fatalf("body=%v", body)
				}
				if strings.Contains(res.Body.String(), "secret backend detail") {
					t.Fatal("internal detail leaked")
				}
			}
		})
	}
}
