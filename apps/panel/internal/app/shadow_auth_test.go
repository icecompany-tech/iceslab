package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type shadowVerifier struct {
	grant *kernel.TokenGrant
}

func (v shadowVerifier) Verify(_ context.Context, c auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	if c.Authorization != "Bearer fixture" {
		return kernel.Principal{}, kernel.Refuse(auth.CodeUnauthorized, "Missing or invalid token")
	}
	return kernel.Principal{Token: v.grant}, nil
}

func TestShadowReadsCheckAccess(t *testing.T) {
	mux := app.ShadowRoutes(nil, nil, kernel.SystemClock{}, nil, "test", shadowVerifier{})
	for _, path := range []string{
		"/api/nodes", "/api/nodes/id", "/api/nodes/id/sync-status", "/api/nodes/id/chain-secret",
		"/api/nodes/id/conn-log", "/api/nodes/id/policy-drawing", "/api/nodes/id/exposure",
		"/api/profiles", "/api/profiles/id", "/api/profiles/id/formats",
		"/api/profiles/id/host-fields", "/api/profiles/id/key-impact",
		"/api/route-policies", "/api/routing-presets", "/api/named-outbounds", "/api/named-outbounds/id",
		"/api/geo-sets", "/api/geo-sets/id", "/api/geo-sets/id/tags?q=a&q=b", "/api/geo-sets/id/rollout-plan",
		"/api/squads", "/api/squads/id", "/api/hosts", "/api/hosts/id", "/api/hosts/id/freshness",
		"/api/users", "/api/users/tags", "/api/users/id", "/api/users/id/usage", "/api/users/id/delivery",
		"/api/users/by-username/example", "/api/users/by-email/example",
		"/api/users/by-subscription-token/example", "/api/users/by-telegram-id/example",
		"/api/cascades", "/api/cascades/id", "/api/cascades/id/status",
		"/api/node-policies", "/api/node-policies/id",
		"/api/bindings", "/api/bindings/id", "/api/bindings/next-free-port",
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusUnauthorized || body(t, w)["error"] != auth.CodeUnauthorized {
			t.Errorf("%s: expected authentication before reading or validating the ID", path)
		}
	}
}

func checkShadowTokenRead(t *testing.T, method, path string, grant kernel.TokenGrant, want int) {
	t.Helper()
	mux := app.ShadowRoutes(nil, nil, kernel.SystemClock{}, nil, "test", shadowVerifier{grant: &grant})
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer fixture")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("status = %d, want %d", w.Code, want)
	}
	if want == http.StatusForbidden && method != http.MethodHead && body(t, w)["error"] != auth.CodeForbidden {
		t.Error("expected FORBIDDEN")
	}
}

func TestShadowSquadAndHostTokenSelections(t *testing.T) {
	// Deliberately invalid inputs let permitted requests reach validation without
	// a database. A denied request must stop before that validation.
	const squad = "GET /api/squads/:id"
	const host = "GET /api/hosts/:id"
	const freshness = "GET /api/hosts/:id/freshness"
	for _, tc := range []struct {
		name, path, scope string
		operations        []string
		status            int
	}{
		{"squad detail", "/api/squads/id", "squads:read", []string{squad}, 400},
		{"squad list only", "/api/squads/id", "squads:read", []string{"GET /api/squads"}, 403},
		{"squad wrong scope", "/api/squads/id", "hosts:read", []string{squad}, 403},
		{"host scope without selection", "/api/hosts?bindingId=", "hosts:read", nil, 400},
		{"host detail without selection", "/api/hosts/id", "hosts:read", nil, 400},
		{"host list outside selectable operations", "/api/hosts?bindingId=", "*", []string{"GET /api/hosts"}, 403},
		{"host detail outside selectable operations", "/api/hosts/id", "*", []string{host}, 403},
		{"freshness selected", "/api/hosts/id/freshness", "hosts:read", []string{freshness}, 400},
		{"freshness alone cannot open host", "/api/hosts/id", "hosts:read", []string{freshness}, 403},
		{"freshness wrong scope", "/api/hosts/id/freshness", "squads:read", []string{freshness}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := kernel.TokenGrant{Scopes: []string{tc.scope}, Operations: tc.operations}
			checkShadowTokenRead(t, http.MethodGet, tc.path, token, tc.status)
		})
	}
}

func TestShadowUserReadPermissions(t *testing.T) {
	const userDetail = "/api/users/not-a-uuid"
	const usage = "GET /api/users/:id/usage"
	const delivery = "GET /api/users/:id/delivery"
	const tags = "GET /api/users/tags"
	for _, tc := range []struct {
		name, method, path, scope string
		operations                []string
		want                      int
	}{
		{"scoped list reaches validation", "GET", "/api/users?limit=0", "users:read", nil, 400},
		{"scoped lookup reaches validation", "GET", "/api/users/by-email/a", "users:read", nil, 400},
		{"subscription scope cannot read user", "GET", userDetail, "sub:read", nil, 403},
		{"subscription scope cannot search", "GET", "/api/users/by-subscription-token/short", "sub:read", nil, 403},
		{"selected usage", "GET", userDetail + "/usage", "users:read", []string{usage}, 400},
		{"selected delivery", "GET", userDetail + "/delivery", "users:read", []string{delivery}, 400},
		{"delivery alone cannot read usage", "GET", userDetail + "/usage", "users:read", []string{delivery}, 403},
		{"usage alone cannot read tags", "GET", "/api/users/tags", "users:read", []string{usage}, 403},
		{"tags require read scope", "GET", "/api/users/tags", "users:write", []string{tags}, 403},
		{"selected list is unavailable", "GET", "/api/users?limit=0", "*", []string{"GET /api/users"}, 403},
		{"selected lookup is unavailable", "GET", "/api/users/by-email/a", "*", []string{"GET /api/users/by-email/:email"}, 403},
		{"lookup takes precedence over usage", "GET", "/api/users/by-email/usage", "users:read", []string{usage}, 403},
		{"unknown lookup prefix falls back to usage", "GET", "/api/users/by-other/usage", "users:read", []string{usage}, 400},
		{"selected GET excludes HEAD", "HEAD", userDetail + "/usage", "users:read", []string{usage}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := kernel.TokenGrant{Scopes: []string{tc.scope}, Operations: tc.operations}
			checkShadowTokenRead(t, tc.method, tc.path, token, tc.want)
		})
	}
}

func TestShadowRoutingReadPermissions(t *testing.T) {
	for _, tc := range []struct {
		path, scope, operation string
		selected               bool
	}{
		{"/api/route-policies", "route-policies:read", "GET /api/route-policies", true},
		{"/api/routing-presets", "routing-presets:read", "GET /api/routing-presets", true},
		{"/api/named-outbounds", "named-outbounds:read", "GET /api/named-outbounds", false},
		{"/api/named-outbounds/id", "named-outbounds:read", "GET /api/named-outbounds/:id", false},
		{"/api/geo-sets", "geo-sets:read", "GET /api/geo-sets", false},
		{"/api/geo-sets/id", "geo-sets:read", "GET /api/geo-sets/:id", false},
		{"/api/geo-sets/id/tags?q=a&q=b", "geo-sets:read", "GET /api/geo-sets/:id/tags", true},
		{"/api/geo-sets/id/rollout-plan", "geo-sets:read", "GET /api/geo-sets/:id/rollout-plan", false},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			checkShadowTokenRead(t, "GET", tc.path, kernel.TokenGrant{Scopes: []string{"users:read"}}, 403)
			checkShadowTokenRead(t, "GET", tc.path, kernel.TokenGrant{Scopes: []string{"*"}, Operations: []string{}}, 403)
			grant := kernel.TokenGrant{Scopes: []string{tc.scope}, Operations: []string{tc.operation}}
			if !tc.selected {
				checkShadowTokenRead(t, "GET", tc.path, grant, 403)
				return
			}
			template := strings.TrimPrefix(tc.operation, "GET ")
			if _, refusal := auth.AuthorizeRoute(kernel.Principal{Token: &grant}, "GET", template); refusal != nil {
				t.Fatal("selected read denied")
			}
			if strings.Contains(tc.path, "/id/") {
				checkShadowTokenRead(t, "GET", tc.path, grant, 400)
			}
		})
	}
}

func TestShadowTopologyReadPermissions(t *testing.T) {
	const status = "GET /api/cascades/:id/status"
	const policies = "GET /api/node-policies"
	const policy = "GET /api/node-policies/:id"
	for _, tc := range []struct {
		name, method, path, scope string
		ops                       []string
		want                      int
	}{
		{"cascade card with scope", "GET", "/api/cascades/id", "cascades:read", nil, 400},
		{"status selected", "GET", "/api/cascades/id/status", "cascades:read", []string{status}, 400},
		{"status cannot read card", "GET", "/api/cascades/id", "*", []string{status}, 403},
		{"cascade list outside selectable operations", "GET", "/api/cascades", "*", []string{"GET /api/cascades"}, 403},
		{"node scope cannot read cascade status", "GET", "/api/cascades/id/status", "nodes:read", []string{status}, 403},
		{"policy card selected", "GET", "/api/node-policies/id", "node-policies:read", []string{policy}, 400},
		{"policy list alone cannot read card", "GET", "/api/node-policies/id", "node-policies:read", []string{policies}, 403},
		{"policy card alone cannot list", "GET", "/api/node-policies", "node-policies:read", []string{policy}, 403},
		{"write scope cannot list policies", "GET", "/api/node-policies", "node-policies:write", []string{policies}, 403},
		{"selected GET excludes HEAD", "HEAD", "/api/node-policies/id", "node-policies:read", []string{policy}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkShadowTokenRead(t, tc.method, tc.path, kernel.TokenGrant{Scopes: []string{tc.scope}, Operations: tc.ops}, tc.want)
		})
	}
}

func TestShadowReadParamLength(t *testing.T) {
	mux := app.ShadowRoutes(nil, nil, kernel.SystemClock{}, nil, "test", shadowVerifier{})
	for _, tc := range []struct {
		value string
		want  int
	}{
		{strings.Repeat("a", 100), 401}, {strings.Repeat("a", 101), 414},
		{strings.Repeat("🙂", 50), 401}, {strings.Repeat("🙂", 51), 414},
	} {
		path := "/api/users/by-email/" + url.PathEscape(tc.value)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path+"?source=fixture", nil))
		if w.Code != tc.want {
			t.Fatalf("status = %d, want %d", w.Code, tc.want)
		}
		if tc.want == 414 {
			b := body(t, w)
			if b["code"] != "FST_ERR_MAX_PARAM_LENGTH" || b["message"] != "'/api/users/by-email/"+tc.value+"' is exceeding the max param length" {
				t.Error("unexpected path-length refusal")
			}
		}
	}
}

func TestShadowRegionsRefusesBeforeReading(t *testing.T) {
	for _, tc := range []struct {
		name, method, bearer string
		grant                kernel.TokenGrant
		status               int
		code                 string
	}{
		{"missing credentials", "GET", "", kernel.TokenGrant{}, 401, "UNAUTHORIZED"},
		{"missing scope", "GET", "fixture", kernel.TokenGrant{Scopes: []string{"nodes:read"}, Operations: []string{"GET /api/regions"}}, 403, "FORBIDDEN"},
		{"empty selection", "GET", "fixture", kernel.TokenGrant{Scopes: []string{"*"}, Operations: []string{}}, 403, "FORBIDDEN"},
		{"HEAD with selected GET", "HEAD", "fixture", kernel.TokenGrant{Scopes: []string{"regions:read"}, Operations: []string{"GET /api/regions"}}, 403, "FORBIDDEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No database is supplied: a refused request must stop before the query.
			mux := app.ShadowRoutes(nil, nil, kernel.SystemClock{}, nil, "test", shadowVerifier{grant: &tc.grant})
			req := httptest.NewRequest(tc.method, "/api/regions?source=parity", nil)
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			if tc.method != http.MethodHead && body(t, w)["error"] != tc.code {
				t.Errorf("want error %s", tc.code)
			}
		})
	}
}
