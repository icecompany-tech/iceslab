package sessions

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestRestartFailureMapping(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
	}{
		{"NODE_NOT_FOUND", 404}, {"NODE_DISABLED", 409}, {"STALE_SESSION", 409}, {"UPDATE_AGENT", 409}, {"RESTART_UNCONFIRMED", 502},
	} {
		got := restartFailure(kernel.Refuse(tc.code, "hidden"))
		if got == nil {
			t.Fatalf("%s returned nil", tc.code)
		}
		answer := got.(*httpjson.Answer)
		if answer.Status != tc.status || len(answer.Body) != 1 || answer.Body["error"] != tc.code {
			t.Fatalf("%s mapping = %#v", tc.code, answer.Body)
		}
	}
	if got := restartFailure(kernel.Refuse("OTHER", "hidden")); got == nil {
		t.Fatal("generic refusal returned nil")
	}
}

type fakeRestarter struct {
	err       error
	restarted bool
}

func (f fakeRestarter) Restart(context.Context, uuid.UUID, RestartInput) (RestartResult, error) {
	return RestartResult{Restarted: f.restarted}, f.err
}

type fakeSnapshot struct{}

func (fakeSnapshot) List(context.Context) (any, error) { return map[string]any{}, nil }

func TestRestartHTTPStatusMapping(t *testing.T) {
	ticket := "0123456789abcdef0123456789abcdef0123456789abcdef"
	body := []byte(`{"engine":"xray","scope":"all-xray-connections","ticket":"` + ticket + `","email":"qa@example.test","address":"127.0.0.1"}`)
	for _, tc := range []struct {
		name, code string
		status     int
	}{
		{"not found", "NODE_NOT_FOUND", 404}, {"disabled", "NODE_DISABLED", 409}, {"stale", "STALE_SESSION", 409}, {"agent", "UPDATE_AGENT", 409}, {"unconfirmed", "RESTART_UNCONFIRMED", 502}, {"other", "OTHER", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("sessions", "test"))
			api.UseMiddleware(httpjson.ParseBody)
			Register(api, api, fakeSnapshot{}, fakeRestarter{err: kernel.Refuse(tc.code, "hidden")})
			req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+uuid.NewString()+"/sessions/restart", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d", w.Code, tc.status)
			}
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(w.Body.Bytes(), []byte("hidden")) {
				t.Fatal("hidden detail leaked")
			}
		})
	}
	for _, tc := range []struct {
		name      string
		restarted bool
		status    int
	}{{"false", false, 502}, {"true", true, 200}} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("sessions", "test"))
			api.UseMiddleware(httpjson.ParseBody)
			Register(api, api, fakeSnapshot{}, fakeRestarter{restarted: tc.restarted})
			req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+uuid.NewString()+"/sessions/restart", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d", w.Code, tc.status)
			}
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if tc.restarted {
				if got["restarted"] != true {
					t.Fatalf("body=%v", got)
				}
			} else if got["error"] != "RESTART_UNCONFIRMED" {
				t.Fatalf("body=%v", got)
			}
		})
	}
}

func TestRestartOpenAPIRequestBodyMatchesParser(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("sessions-openapi", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	Register(api, api, fakeSnapshot{}, fakeRestarter{restarted: true})
	op := api.OpenAPI().Paths["/api/nodes/{nodeId}/sessions/restart"].Post
	if op == nil || op.RequestBody == nil || !op.RequestBody.Required {
		t.Fatal("restart operation has no required request body")
	}
	schema := op.RequestBody.Content["application/json"].Schema
	if schema == nil || schema.AdditionalProperties != false {
		t.Fatal("restart body is not a closed JSON object")
	}
	want := []string{"engine", "scope", "ticket", "email", "address"}
	if len(schema.Required) != len(want) {
		t.Fatalf("required fields=%v", schema.Required)
	}
	for i, name := range want {
		if schema.Required[i] != name || schema.Properties[name] == nil {
			t.Fatalf("required field %q missing from schema", name)
		}
	}
	if got := schema.Properties["ticket"].Pattern; got != `^[a-f0-9]{48}$` {
		t.Fatalf("ticket pattern=%q", got)
	}
	if got := schema.Properties["engine"].Enum; len(got) != 1 || got[0] != "xray" {
		t.Fatalf("engine enum=%v", got)
	}
}
