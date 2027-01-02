package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type readCaller struct{ token *kernel.TokenGrant }

func (c readCaller) Verify(context.Context, auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	return kernel.Principal{AdminID: "fixture-admin", Token: c.token}, nil
}

func TestAuthenticatedReadSerializesForItsCaller(t *testing.T) {
	const operation = "GET /api/nodes/:id"
	const full = `{"visible":"yes","config":{"tlsKey":"fixture","limit":9007199254740993}}`
	const masked = `{"visible":"yes","config":{"limit":9007199254740993}}`
	const failure = `{"error":"INTERNAL_ERROR","message":"Internal server error"}`
	for _, tc := range []struct {
		name   string
		grant  *kernel.TokenGrant
		fail   bool
		status int
		want   string
	}{
		{"session", nil, false, 200, full},
		{"full grant", &kernel.TokenGrant{Scopes: []string{"*"}}, false, 200, full},
		{"resource grant", &kernel.TokenGrant{Scopes: []string{"nodes:read"}}, false, 200, masked},
		{"selected grant", &kernel.TokenGrant{Scopes: []string{"*"}, Operations: []string{operation}}, false, 200, masked},
		{"store error for session", nil, true, 500, failure},
		{"store error for token", &kernel.TokenGrant{Scopes: []string{"nodes:read"}}, true, 500, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			routes := authenticatedReads(humago.New(mux, apiConfig("test")), readCaller{tc.grant})
			type output struct{ Body json.RawMessage }
			huma.Register(routes, huma.Operation{OperationID: "fixtureNode", Method: http.MethodGet, Path: "/api/nodes/{id}"},
				func(context.Context, *struct {
					ID string `path:"id"`
				}) (*output, error) {
					if tc.fail {
						return nil, errors.New("fixture private store diagnostic")
					}
					return &output{Body: json.RawMessage(full)}, nil
				})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/nodes/fixture?expand=1", nil))
			if w.Code != tc.status || w.Body.String() != tc.want {
				t.Fatalf("status %d, body %s", w.Code, w.Body)
			}
		})
	}
}
