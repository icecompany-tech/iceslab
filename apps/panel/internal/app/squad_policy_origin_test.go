package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
)

// A malformed list stops in field validation (400) only if the caller
// reached the handler. Real successful updates run on the PostgreSQL stand.
func TestSquadPolicyOrigin(t *testing.T) {
	const local = "https://panel.test"
	for _, tc := range []struct {
		name    string
		origins []string
		scope   string
		want    int
	}{
		{"missing", nil, "", 403},
		{"foreign", []string{"https://other.test"}, "", 403},
		{"duplicate", []string{local, local}, "", 403},
		{"trusted", []string{local}, "", 400},
		{"configured Vite origin", []string{"http://localhost:5173"}, "", 400},
		{"other dev port", []string{"http://localhost:5174"}, "", 403},
		{"other dev host", []string{"http://127.0.0.1:5173"}, "", 403},
		{"token write", nil, "squads:write", 400},
		{"token read", nil, "squads:read", 403},
	} {
		var grant *kernel.TokenGrant
		if tc.scope != "" {
			grant = &kernel.TokenGrant{Scopes: []string{tc.scope}}
		}
		mux := http.NewServeMux()
		api := humago.New(mux, apiConfig("test"))
		ops := authenticatedRoutes(api, shadowVerifier{grant: grant}, httpjson.ParseBody)
		squads.RegisterWrites(originCheckedField(ops, []string{local, "http://localhost:5173"}, "policyIds", "exitAcl"), nil)
		for method, path := range map[string]string{"PUT": "/api/squads/00000000-0000-4000-8000-000000000001", "POST": "/api/squads"} {
			for _, field := range []string{"policyIds", "exitAcl"} {
				req := httptest.NewRequest(method, path, strings.NewReader(`{"name":"test","`+field+`":false}`))
				req.Header.Set("Authorization", "Bearer fixture")
				req.Header.Set("Content-Type", "application/json")
				for _, origin := range tc.origins {
					req.Header.Add("Origin", origin)
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				if w.Code != tc.want {
					t.Errorf("%s %s %s: status %d want %d", method, field, tc.name, w.Code, tc.want)
				}
			}
		}
	}
}
