package parity_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const delegatedReadRoute = "GET /api/users/:id/endpoints"

var shadowReadRoutes = [...]string{
	"GET /api/bindings",
	"GET /api/bindings/:id",
	"GET /api/bindings/next-free-port",
	"GET /api/cascades",
	"GET /api/cascades/:id",
	"GET /api/cascades/:id/status",
	"GET /api/geo-sets",
	"GET /api/geo-sets/:id",
	"GET /api/geo-sets/:id/rollout-plan",
	"GET /api/geo-sets/:id/tags",
	"GET /api/hosts",
	"GET /api/hosts/:id",
	"GET /api/hosts/:id/freshness",
	"GET /api/named-outbounds",
	"GET /api/named-outbounds/:id",
	"GET /api/node-policies",
	"GET /api/node-policies/:id",
	"GET /api/nodes",
	"GET /api/nodes/:id",
	"GET /api/nodes/:id/chain-secret",
	"GET /api/nodes/:id/conn-log",
	"GET /api/nodes/:id/exposure",
	"GET /api/nodes/:id/policy-drawing",
	"GET /api/nodes/:id/sync-status",
	"GET /api/profiles",
	"GET /api/profiles/:id",
	"GET /api/profiles/:id/formats",
	"GET /api/profiles/:id/host-fields",
	"GET /api/profiles/:id/key-impact",
	"GET /api/regions",
	"GET /api/route-policies",
	"GET /api/routing-presets",
	"GET /api/squads",
	"GET /api/squads/:id",
	"GET /api/users",
	"GET /api/users/:id",
	"GET /api/users/:id/delivery",
	"GET /api/users/:id/usage",
	"GET /api/users/by-email/:email",
	"GET /api/users/by-subscription-token/:token",
	"GET /api/users/by-telegram-id/:telegramId",
	"GET /api/users/by-username/:username",
	"GET /api/users/tags",
}

func validateReadCoverage(answers []readAnswer, handles func(*http.Request) bool) error {
	counts := map[string]int{delegatedReadRoute: 0}
	for _, route := range shadowReadRoutes {
		counts[route] = 0
	}
	for i, a := range answers {
		if _, known := counts[a.Route]; !known {
			// Route names and URLs from the oracle can contain credentials.
			return fmt.Errorf("oracle answer %d declares an unexpected route", i+1)
		}
		u, err := url.ParseRequestURI(a.URL)
		if err != nil || u.IsAbs() || !matchesReadPath(a.Route, u.EscapedPath()) {
			return fmt.Errorf("oracle answer %d has an invalid URL for %s", i+1, a.Route)
		}
		if a.Status < 100 || a.Status > 599 {
			return fmt.Errorf("oracle answer %d has no valid HTTP status for %s", i+1, a.Route)
		}
		served := handles(&http.Request{Method: http.MethodGet, URL: u})
		switch {
		case a.Route == delegatedReadRoute && served:
			return fmt.Errorf("Go unexpectedly handles delegated route %s", a.Route)
		case a.Route != delegatedReadRoute && !served:
			return fmt.Errorf("Go does not handle oracle answer %d for %s", i+1, a.Route)
		}
		counts[a.Route]++
	}
	missing := make(map[string]bool)
	for route, count := range counts {
		if count == 0 {
			missing[route] = true
		}
	}
	if len(missing) != 0 {
		return fmt.Errorf("oracle has no answers for %s", strings.Join(keys(missing), ", "))
	}
	return nil
}

func matchesReadPath(route, path string) bool {
	want := strings.Split(strings.TrimPrefix(route, "GET "), "/")
	got := strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i, segment := range want {
		if strings.HasPrefix(segment, ":") {
			if got[i] == "" {
				return false
			}
		} else if got[i] != segment {
			return false
		}
	}
	return true
}

func TestReadCoverageRequiresOracleAndHandlers(t *testing.T) {
	if len(shadowReadRoutes) != 43 {
		t.Fatalf("expected 43 shadow routes, got %d", len(shadowReadRoutes))
	}
	var full []readAnswer
	routes := append(append([]string(nil), shadowReadRoutes[:]...), delegatedReadRoute)
	for _, route := range routes {
		parts := strings.Split(strings.TrimPrefix(route, "GET "), "/")
		for i, part := range parts {
			if strings.HasPrefix(part, ":") {
				parts[i] = "fixture"
			}
		}
		full = append(full, readAnswer{Route: route, URL: strings.Join(parts, "/"), Status: 200})
	}
	serves := func(r *http.Request) bool { return r.URL.Path != "/api/users/fixture/endpoints" }
	if err := validateReadCoverage(full, serves); err != nil {
		t.Fatal(err)
	}

	t.Run("shortened oracle", func(t *testing.T) {
		err := validateReadCoverage(full[1:], serves)
		if err == nil || !strings.Contains(err.Error(), "oracle has no answers for GET /api/bindings") {
			t.Fatalf("unexpected coverage result: %v", err)
		}
	})
	t.Run("missing handler", func(t *testing.T) {
		err := validateReadCoverage(full, func(r *http.Request) bool {
			return serves(r) && r.URL.Path != "/api/regions"
		})
		if err == nil || !strings.Contains(err.Error(), "for GET /api/regions") {
			t.Fatalf("unexpected coverage result: %v", err)
		}
	})
	t.Run("delegation is required", func(t *testing.T) {
		err := validateReadCoverage(full, func(*http.Request) bool { return true })
		if err == nil || !strings.Contains(err.Error(), "unexpectedly handles delegated route") {
			t.Fatalf("unexpected coverage result: %v", err)
		}
	})
	t.Run("unexpected route", func(t *testing.T) {
		unexpected := append(full, readAnswer{Route: "GET /api/unlisted"})
		err := validateReadCoverage(unexpected, serves)
		if err == nil || !strings.Contains(err.Error(), "declares an unexpected route") {
			t.Fatalf("unexpected coverage result: %v", err)
		}
	})
}
