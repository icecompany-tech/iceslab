package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type profileConnectFake struct {
	results []ProfileConnectResult
	err     error
	called  int
	id      uuid.UUID
}

func (f *profileConnectFake) TestConnect(_ context.Context, id uuid.UUID) ([]ProfileConnectResult, error) {
	f.called++
	f.id = id
	return f.results, f.err
}

type profileConnectVerifier struct {
	principal kernel.Principal
}

func (v profileConnectVerifier) Verify(context.Context, auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	return v.principal, nil
}

func profileConnectHTTP(t *testing.T, principal kernel.Principal, fake *profileConnectFake, path string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	registerTestConnect(authenticatedRoutes(api, profileConnectVerifier{principal}, nil), fake)
	req := httptest.NewRequest(http.MethodPost, path, nil)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	return res
}

func TestRegisterTestConnectHTTP(t *testing.T) {
	id := uuid.New()
	hostID := uuid.NewString()
	latency := 12
	fake := &profileConnectFake{results: []ProfileConnectResult{{
		BindingID: "binding-1", HostID: &hostID, HostRemark: "edge", Protocol: "xray",
		NodeName: "node-a", Endpoint: "203.0.113.10", Port: 443, Probe: "tls", Kind: "endpoint",
		SNI: &hostID, OK: true, LatencyMS: &latency,
	}}}
	res := profileConnectHTTP(t, kernel.Principal{AdminID: "admin-1", Role: "admin"}, fake, "/api/profiles/"+id.String()+"/test-connect")
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	var body struct {
		Results []ProfileConnectResult `json:"results"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Results) != 1 || body.Results[0].BindingID != "binding-1" || !body.Results[0].OK {
		t.Fatalf("unexpected body=%s", res.Body.String())
	}
	if fake.called != 1 || fake.id != id {
		t.Fatalf("fake called=%d id=%s", fake.called, fake.id)
	}
}

func TestRegisterTestConnectHTTPFailuresAndScope(t *testing.T) {
	id := uuid.NewString()
	for _, tc := range []struct {
		name      string
		principal kernel.Principal
		path      string
		err       error
		want      int
		called    bool
		wantError string
	}{
		{name: "invalid id", principal: kernel.Principal{AdminID: "admin-1", Role: "admin"}, path: "/api/profiles/not-a-uuid/test-connect", want: http.StatusBadRequest},
		{name: "not found", principal: kernel.Principal{AdminID: "admin-1", Role: "admin"}, path: "/api/profiles/" + id + "/test-connect", err: ErrProfileConnectNotFound, want: http.StatusNotFound, called: true, wantError: "NOT_FOUND"},
		{name: "internal masked", principal: kernel.Principal{AdminID: "admin-1", Role: "admin"}, path: "/api/profiles/" + id + "/test-connect", err: errors.New("dial secret"), want: http.StatusInternalServerError, called: true, wantError: "INTERNAL_ERROR"},
		{name: "token missing profiles write", principal: kernel.Principal{Token: &kernel.TokenGrant{Scopes: []string{"nodes:read"}}}, path: "/api/profiles/" + id + "/test-connect", want: http.StatusForbidden},
		{name: "token operation is not selectable", principal: kernel.Principal{Token: &kernel.TokenGrant{Scopes: []string{"profiles:write"}, Operations: []string{"POST /api/profiles/:id/test-connect"}}}, path: "/api/profiles/" + id + "/test-connect", want: http.StatusForbidden},
		{name: "scoped token allowed", principal: kernel.Principal{Token: &kernel.TokenGrant{Scopes: []string{"profiles:write"}}}, path: "/api/profiles/" + id + "/test-connect", want: http.StatusOK, called: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &profileConnectFake{err: tc.err}
			res := profileConnectHTTP(t, tc.principal, fake, tc.path)
			if res.Code != tc.want {
				t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
			}
			if (fake.called > 0) != tc.called {
				t.Fatalf("called=%d want called=%v", fake.called, tc.called)
			}
			if tc.wantError != "" {
				var body map[string]any
				if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body["error"] != tc.wantError {
					t.Fatalf("body=%v", body)
				}
				if strings.Contains(res.Body.String(), "dial secret") {
					t.Fatal("internal detail leaked")
				}
			}
		})
	}
}

func TestRegisterTestConnectEmptyResultsAreArray(t *testing.T) {
	id := uuid.NewString()
	fake := &profileConnectFake{}
	res := profileConnectHTTP(t, kernel.Principal{AdminID: "admin-1", Role: "admin"}, fake, "/api/profiles/"+id+"/test-connect")
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"results":[]}` {
		t.Fatalf("status=%d body=%q", res.Code, res.Body.String())
	}
}

func TestRegisterTestConnectDestJSON(t *testing.T) {
	host := "sni.example"
	fake := &profileConnectFake{results: []ProfileConnectResult{{
		BindingID: "reality-dest", HostRemark: "REALITY dest", Protocol: "xray", NodeName: "-",
		Endpoint: "cdn.example", Port: 443, Probe: "tls", Kind: "dest", SNI: &host, OK: false,
	}}}
	res := profileConnectHTTP(t, kernel.Principal{AdminID: "admin-1", Role: "admin"}, fake, "/api/profiles/"+uuid.NewString()+"/test-connect")
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	var body struct {
		Results []ProfileConnectResult `json:"results"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Results) != 1 || body.Results[0].Kind != "dest" || body.Results[0].BindingID != "reality-dest" || body.Results[0].SNI == nil || *body.Results[0].SNI != "sni.example" {
		t.Fatalf("dest body=%s", res.Body.String())
	}
}
