package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type releaseAccessVerifier struct{ p kernel.Principal }

func (v releaseAccessVerifier) Verify(context.Context, auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	return v.p, nil
}

func TestCoreReleaseSessionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name           string
		p              kernel.Principal
		admin, choices int
	}{
		{"admin", kernel.Principal{AdminID: "fixture", Role: "admin"}, 204, 204},
		{"operator", kernel.Principal{AdminID: "fixture", Role: "operator"}, 403, 204},
		{"token", kernel.Principal{Role: "admin", Token: &kernel.TokenGrant{Scopes: []string{"*"}}}, 403, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, apiConfig("test"))
			for _, r := range []struct {
				policy sessionPolicy
				path   string
				want   int
				op     string
			}{{coreReleaseAdmin, "/api/core-releases", tc.admin, "inventory"}, {coreReleaseSession, "/api/core-releases/xray/choices", tc.choices, "choices"}} {
				g := authenticatedGroup(api, releaseAccessVerifier{tc.p}, nil, r.policy)
				huma.Register(g, huma.Operation{Method: "GET", Path: r.path, OperationID: r.op, DefaultStatus: 204}, func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequest("GET", r.path, nil))
				if w.Code != r.want {
					t.Fatalf("%s got %d want %d", r.path, w.Code, r.want)
				}
				if w.Code == 403 {
					var body map[string]any
					if json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body) != 1 || body["error"] != "ADMIN_SESSION_REQUIRED" {
						t.Fatal("unexpected release refusal")
					}
				}
			}
		})
	}
}
