package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

const (
	probePath = "/api/blackhole/edge-probe/whoami"
	// Two proxies in front, the client is the second from the right.
	nginxChain = "203.0.113.9, 172.18.0.5"
	client     = "203.0.113.9"
)

type fakeVerifier struct {
	refusal *kernel.Refusal
	seen    auth.Credentials
}

func (f *fakeVerifier) Verify(_ context.Context, c auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	f.seen = c
	if f.refusal != nil {
		return kernel.Principal{}, f.refusal
	}
	return kernel.Principal{AdminID: "a1", Role: "admin"}, nil
}

type alerts struct {
	mu   sync.Mutex
	sent []string
}

func (a *alerts) Alert(text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, text)
}

type standOptions struct {
	probe     bool
	countries []string
	upstream  http.HandlerFunc
}

type stand struct {
	edge    http.Handler
	redis   *miniredis.Miniredis
	auth    *fakeVerifier
	alerts  *alerts
	backend *struct {
		mu    sync.Mutex
		calls int
		xff   []string
	}
}

func newStand(t *testing.T, o standOptions) *stand {
	t.Helper()
	s := &stand{
		redis:  miniredis.RunT(t),
		auth:   &fakeVerifier{},
		alerts: &alerts{},
		backend: &struct {
			mu    sync.Mutex
			calls int
			xff   []string
		}{},
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.backend.mu.Lock()
		s.backend.calls++
		s.backend.xff = r.Header.Values("X-Forwarded-For")
		s.backend.mu.Unlock()
		if o.upstream != nil {
			o.upstream.ServeHTTP(w, r)
			return
		}
		w.Header().Set("X-From", "old-backend")
		_, _ = io.WriteString(w, r.RequestURI)
	}))
	t.Cleanup(backend.Close)
	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Addr: s.redis.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	h, err := app.NewHandler(app.Parts{
		Settings: settings.Settings{
			TSBackend:             backendURL,
			EdgeProbe:             o.probe,
			AdminAllowedCountries: o.countries,
			HoneypotBanTTL:        time.Hour,
		},
		Version: "test",
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Gates:   gate.NewStore(client),
		Alerts:  s.alerts,
		Auth:    s.auth,
		Client:  clientip.New(2),
	})
	if err != nil {
		t.Fatal(err)
	}
	s.edge = h
	return s
}

func (s *stand) do(method, target string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = "172.18.0.5:44000"
	r.Header.Set("X-Forwarded-For", nginxChain)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.edge.ServeHTTP(w, r)
	return w
}

func body(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %v", w.Body, err)
	}
	return out
}

func TestEverythingGoesToTheOldBackendWithOneAddress(t *testing.T) {
	s := newStand(t, standOptions{})
	for _, target := range []string{
		"/api/users?page=2", "/api/regions", "/sub/abc", "/health", "/admin/queues/", "/api/nodes/bootstrap/x",
		"/api/internal/geo-sets/upload", probePath,
	} {
		w := s.do(http.MethodGet, target, nil)
		if w.Code != http.StatusOK || w.Header().Get("X-From") != "old-backend" || w.Body.String() != target {
			t.Errorf("%s: %d %q %q", target, w.Code, w.Header().Get("X-From"), w.Body)
		}
		if len(s.backend.xff) != 1 || s.backend.xff[0] != client {
			t.Errorf("%s: the old backend got X-Forwarded-For %v", target, s.backend.xff)
		}
	}
}

// The operator's list of client links still comes from the TS subscription
// generator. Exercise the public edge and check that its caller and response
// survive the hop, including refusals from the backend.
func TestUserEndpointsThroughLegacy(t *testing.T) {
	const target = "/api/users/00000000-0000-4000-8000-000000000001/endpoints?hint=%2B&hint="
	const ok = `{"endpoints":[{"protocol":"amneziawg","engine":"amneziawg","label":"Fixture","nodeId":"00000000-0000-4000-8000-000000000002","host":"fixture.invalid","port":51820,"uri":"https://fixture.invalid/sub/fixture?format=wgconf&node=fixture"}]}`
	for _, tc := range []struct {
		name, authorization, cookie string
		status                      int
		payload                     string
	}{
		{"operator session", "", "iceslab_auth=fixture-session", 200, ok},
		{"permitted token", "Bearer fixture-sub-read", "", 200, ok},
		{"anonymous", "", "", 401, `{"error":"UNAUTHORIZED","message":"Missing or invalid token"}`},
		{"denied token", "Bearer fixture-users-read", "", 403, `{"error":"FORBIDDEN","message":"API token is missing the required scope (sub:read) for this route"}`},
		{"missing user", "Bearer fixture-sub-read", "", 404, `{"error":"NOT_FOUND","message":"user not found"}`},
		{"revoked subscription", "Bearer fixture-sub-read", "", 403, `{"error":"FORBIDDEN","message":"Subscription is REVOKED"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy := func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.RequestURI != target {
					t.Error("the endpoint request changed before it reached the backend")
				}
				if r.Header.Get("Authorization") != tc.authorization || r.Header.Get("Cookie") != tc.cookie {
					t.Error("the backend received different credentials")
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.payload)
			}
			s := newStand(t, standOptions{probe: true, upstream: legacy})
			headers := map[string]string{}
			if tc.authorization != "" {
				headers["Authorization"] = tc.authorization
			}
			if tc.cookie != "" {
				headers["Cookie"] = tc.cookie
			}
			w := s.do(http.MethodGet, target, headers)
			if w.Code != tc.status || w.Header().Get("Content-Type") != "application/json; charset=utf-8" || w.Body.String() != tc.payload {
				t.Fatalf("backend response changed at the edge (status %d, want %d)", w.Code, tc.status)
			}
		})
	}
}

func TestAForgedAddressDoesNotMoveTheClient(t *testing.T) {
	s := newStand(t, standOptions{})
	s.do(http.MethodGet, "/api/users", map[string]string{"X-Forwarded-For": "8.8.8.8, 1.1.1.1, " + nginxChain})
	if len(s.backend.xff) != 1 || s.backend.xff[0] != client {
		t.Fatalf("X-Forwarded-For = %v", s.backend.xff)
	}
}

func TestLivenessStandsBeforeTheGates(t *testing.T) {
	s := newStand(t, standOptions{})
	if err := s.redis.Set(gate.BanKey(client), "1"); err != nil {
		t.Fatal(err)
	}
	s.redis.Close()
	w := s.do(http.MethodGet, "/-/live", nil)
	if w.Code != http.StatusOK || body(t, w)["version"] != "test" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if s.backend.calls != 0 {
		t.Fatal("liveness asked the old backend")
	}
}

func TestABannedAddressStopsHereOnEitherKindOfRoute(t *testing.T) {
	s := newStand(t, standOptions{probe: true})
	if err := s.redis.Set(gate.BanKey(client), "1"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/api/users", probePath} {
		w := s.do(http.MethodGet, target, nil)
		if w.Code != http.StatusForbidden || body(t, w)["error"] != "FORBIDDEN" {
			t.Errorf("%s: %d %s", target, w.Code, w.Body)
		}
	}
	if s.backend.calls != 0 {
		t.Fatal("a banned request reached the old backend")
	}
}

func TestTheTrapBansForTheOtherSideToo(t *testing.T) {
	s := newStand(t, standOptions{})
	w := s.do(http.MethodGet, "/.env", nil)
	if w.Code != http.StatusNotFound || w.Body.String() != gate.TrapBody {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !s.redis.Exists(gate.BanKey(client)) {
		t.Fatal("no ban in the key the old backend reads")
	}
	if len(s.alerts.sent) != 1 {
		t.Fatalf("alerts: %v", s.alerts.sent)
	}
	if s.backend.calls != 0 {
		t.Fatal("the trap reached the old backend")
	}
}

func TestTheCountryGateOnAPassedRequest(t *testing.T) {
	s := newStand(t, standOptions{countries: []string{"DE"}})
	w := s.do(http.MethodGet, "/api/users", map[string]string{"CF-IPCountry": "RU"})
	if w.Code != http.StatusForbidden || body(t, w)["error"] != "GEO_BLOCKED" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := s.do(http.MethodGet, "/api/users", map[string]string{"CF-IPCountry": "DE"}); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestAPassedRequestIsNotCountedHere(t *testing.T) {
	s := newStand(t, standOptions{probe: true})
	limitKey := gate.LimitKey(client)
	for range 150 {
		if w := s.do(http.MethodGet, "/api/users", nil); w.Code != http.StatusOK || w.Header().Get("X-Ratelimit-Limit") != "" {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
	}
	if s.redis.Exists(limitKey) {
		t.Fatal("a passed request was counted, the old backend counts it too")
	}
	for i := 1; i <= 100; i++ {
		if w := s.do(http.MethodGet, probePath, nil); w.Code != http.StatusOK {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body)
		}
	}
	w := s.do(http.MethodGet, probePath, nil)
	if w.Code != http.StatusTooManyRequests || body(t, w)["error"] != "RATE_LIMITED" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// The same key the old backend counts in: the budget is one.
	if w := s.do(http.MethodGet, "/api/users", nil); w.Code != http.StatusOK {
		t.Fatalf("a passed request is the old backend's to limit: %d", w.Code)
	}
}

func TestWithRedisAwayOwnRoutesRefuseAndPassedOnesPass(t *testing.T) {
	s := newStand(t, standOptions{probe: true})
	s.redis.Close()
	if w := s.do(http.MethodGet, probePath, nil); w.Code != http.StatusServiceUnavailable || body(t, w)["error"] != "GATE_UNAVAILABLE" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := s.do(http.MethodGet, "/api/users", nil); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestTheProbe(t *testing.T) {
	s := newStand(t, standOptions{probe: true})
	w := s.do(http.MethodGet, probePath, map[string]string{"Authorization": "Bearer abc", "Cookie": "iceslab_auth=tok"})
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := body(t, w)
	if got["adminId"] != "a1" || got["role"] != "admin" || got["client"] != client {
		t.Fatalf("%v", got)
	}
	if s.auth.seen.Authorization != "Bearer abc" || s.auth.seen.Cookie != "tok" {
		t.Fatalf("%+v", s.auth.seen)
	}
	if s.backend.calls != 0 {
		t.Fatal("the probe asked the old backend")
	}
}

func TestARefusalIsInTheOldShape(t *testing.T) {
	s := newStand(t, standOptions{probe: true})
	s.auth.refusal = kernel.Refuse(auth.CodeUnauthorized, "Signed out")
	w := s.do(http.MethodGet, probePath, nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := body(t, w)
	if got["error"] != "UNAUTHORIZED" || got["message"] != "Signed out" || len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q", ct)
	}
}

// The committed description is what the routes make. The other direction, a client
// generated from it, starts with the first real route.
func TestTheSpecIsCommitted(t *testing.T) {
	const path = "../../api/openapi.json"
	got, err := app.Spec(app.Parts{Version: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte(`"openapi": "3.1`)) {
		t.Fatalf("not OpenAPI 3.1:\n%s", got[:200])
	}
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the routes, regenerate with UPDATE_GOLDEN=1", path)
	}
}
