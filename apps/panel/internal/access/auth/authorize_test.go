package auth_test

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestTokenRoutePermissions(t *testing.T) {
	const selected = "GET /api/regions"
	cases := []struct {
		name       string
		method     string
		route      string
		scopes     []string
		operations []string
		allowed    bool
		redact     bool
	}{
		{"legacy full", "GET", "/api/regions", nil, nil, true, false},
		{"empty selection", "GET", "/api/regions", nil, []string{}, false, false},
		{"selected full", "GET", "/api/regions", []string{"*"}, []string{selected}, true, true},
		{"selected without scope", "GET", "/api/regions", []string{"nodes:read"}, []string{selected}, false, false},
		{"selected method differs", "HEAD", "/api/regions", []string{"regions:read"}, []string{selected}, false, false},
		{"unreviewed operation", "GET", "/api/users/:id/endpoints", []string{"*"}, []string{"GET /api/users/:id/endpoints"}, false, false},
		{"registered parameter", "GET", "/api/nodes/:id", []string{"nodes:read"}, []string{"GET /api/nodes/:id"}, true, true},
		{"concrete path in token", "GET", "/api/nodes/:id", []string{"nodes:read"}, []string{"GET /api/nodes/123"}, false, false},
		{"monitor head", "HEAD", "/api/system/version", []string{"monitor:read"}, nil, true, true},
		{"monitor selected head", "HEAD", "/api/system/version", []string{"monitor:read"}, []string{"GET /api/system/version"}, false, false},
		{"monitor write", "POST", "/api/dashboard/overview", []string{"monitor:read"}, nil, false, false},
		{"monitor other route", "GET", "/api/regions", []string{"monitor:read"}, nil, false, false},
		{"read does not grant endpoints", "HEAD", "/api/users/:id/endpoints", []string{"users:read"}, nil, false, false},
		{"subscription scope", "GET", "/api/users/:id/endpoints", []string{"sub:read"}, nil, true, true},
		{"read does not grant chain secret", "GET", "/api/nodes/:id/chain-secret", []string{"nodes:read"}, nil, false, false},
		{"chain secret needs write", "GET", "/api/nodes/:id/chain-secret", []string{"nodes:write"}, nil, true, true},
		{"outside API", "GET", "/metrics", []string{"monitor:read"}, nil, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			principal := kernel.Principal{Token: &kernel.TokenGrant{Scopes: tc.scopes, Operations: tc.operations}}
			redact, refusal := auth.AuthorizeRoute(principal, tc.method, tc.route)
			if (refusal == nil) != tc.allowed || redact != tc.redact {
				t.Fatalf("redact=%v, refusal=%v", redact, refusal)
			}
			if refusal != nil && (refusal.Code != auth.CodeForbidden || auth.StatusOf(refusal) != 403) {
				t.Fatalf("unexpected refusal: %+v", refusal)
			}
		})
	}
}

func TestSessionIsNotTokenRestricted(t *testing.T) {
	if redact, refusal := auth.AuthorizeRoute(kernel.Principal{AdminID: "operator"}, "GET", "/api/regions"); refusal != nil || redact {
		t.Fatalf("operator session: redact=%v, refusal=%v", redact, refusal)
	}
}
