package gate_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
)

type fakeStore struct {
	banned  map[string]bool
	reads   int
	bans    []string
	err     error
	current int64
}

func (f *fakeStore) Banned(_ context.Context, ip string) (bool, error) {
	f.reads++
	if f.err != nil {
		return false, f.err
	}
	return f.banned[ip], nil
}

func (f *fakeStore) Ban(_ context.Context, ip string, _ time.Duration) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	first := !f.banned[ip]
	f.banned[ip] = true
	f.bans = append(f.bans, ip)
	return first, nil
}

func (f *fakeStore) CountRequest(_ context.Context, _ string) (gate.LimitVerdict, error) {
	if f.err != nil {
		return gate.LimitVerdict{}, f.err
	}
	f.current++
	allowed := f.current <= gate.LimitPerMinute
	rem := gate.LimitPerMinute - int(f.current)
	if rem < 0 {
		rem = 0
	}
	return gate.LimitVerdict{Allowed: allowed, Remaining: rem, ResetSeconds: 60, TTL: time.Minute}, nil
}

type fakeAlerts struct{ sent []string }

func (f *fakeAlerts) Alert(text string) { f.sent = append(f.sent, text) }

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type stand struct {
	store  *fakeStore
	alerts *fakeAlerts
	clock  *clock
	edge   *gate.Edge
	passed int
}

func newStand(countries []string) *stand {
	s := &stand{store: &fakeStore{banned: map[string]bool{}}, alerts: &fakeAlerts{}, clock: &clock{t: time.Unix(1_800_000_000, 0)}}
	s.edge = gate.NewEdge(gate.EdgeOptions{
		Store:     s.store,
		Alerts:    s.alerts,
		Countries: countries,
		BanTTL:    time.Hour,
		ClientOf:  func(r *http.Request) string { return clientip.New(1).From(r.RemoteAddr, r.Header["X-Forwarded-For"]) },
		Routable:  clientip.IsPublicRoutable,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:       s.clock.now,
	})
	return s
}

func (s *stand) do(url, ip string, own bool, header map[string]string) *httptest.ResponseRecorder {
	h := s.edge.Wrap(func(*http.Request) bool { return own }, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.passed++
		w.WriteHeader(http.StatusTeapot)
	}))
	r := httptest.NewRequest(http.MethodGet, url, nil)
	r.RemoteAddr = "10.0.0.2:1"
	r.Header.Set("X-Forwarded-For", ip)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestABannedAddressIsRefusedInTheOldWords(t *testing.T) {
	s := newStand(nil)
	s.store.banned["203.0.113.9"] = true
	w := s.do("/api/users", "203.0.113.9", false, nil)
	if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != `{"error":"FORBIDDEN"}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if s.passed != 0 {
		t.Fatal("passed on")
	}
}

func TestTheOtherSidesBanIsSeenOnceTheNegativeCacheRunsOut(t *testing.T) {
	s := newStand(nil)
	const ip = "203.0.113.10"
	if w := s.do("/api/users", ip, false, nil); w.Code != http.StatusTeapot {
		t.Fatalf("first: %d", w.Code)
	}
	reads := s.store.reads
	s.store.banned[ip] = true // the old backend's trap, say
	if w := s.do("/api/users", ip, false, nil); w.Code != http.StatusTeapot {
		t.Fatalf("within 5 s the cached answer holds: %d", w.Code)
	}
	if s.store.reads != reads {
		t.Fatal("the cache did not answer")
	}
	s.clock.t = s.clock.t.Add(5*time.Second + time.Millisecond)
	if w := s.do("/api/users", ip, false, nil); w.Code != http.StatusForbidden {
		t.Fatalf("after 5 s the ban holds here too: %d", w.Code)
	}
}

func TestTheTrapBansAPublicAddressOnceAndAlertsOnce(t *testing.T) {
	s := newStand(nil)
	const ip = "203.0.113.11"
	w := s.do("/.env?x=1", ip, false, nil)
	if w.Code != http.StatusNotFound || w.Body.String() != gate.TrapBody {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("content type %q", ct)
	}
	if len(s.store.bans) != 1 || len(s.alerts.sent) != 1 {
		t.Fatalf("bans %v alerts %v", s.store.bans, s.alerts.sent)
	}
	// The ban holds at once on this side, without waiting out the cache.
	if w := s.do("/api/users", ip, false, nil); w.Code != http.StatusForbidden {
		t.Fatalf("after the trap: %d", w.Code)
	}
}

func TestTheTrapDoesNotBanWhatIsNotPublicButAnswersTheSame(t *testing.T) {
	s := newStand(nil)
	for _, ip := range []string{"10.1.1.1", "127.0.0.1", "0:0:0:0:0:0:0:1", "febf::1", "::ffff:10.0.0.1", "not-an-ip"} {
		w := s.do("/wp-admin/x", ip, false, nil)
		if w.Code != http.StatusNotFound || w.Body.String() != gate.TrapBody {
			t.Errorf("%s: %d", ip, w.Code)
		}
	}
	if len(s.store.bans) != 0 || len(s.alerts.sent) != 0 {
		t.Fatalf("bans %v", s.store.bans)
	}
}

func TestTrapPaths(t *testing.T) {
	for url, want := range map[string]bool{
		"/.env":            true,
		"/.ENV?x":          true,
		"/.git/config":     true,
		"/.git/HEAD":       true,
		"/wp-login.php":    true,
		"/WordPress/x":     true,
		"/phpmyadmin":      true,
		"/server-status":   true,
		"/env":             false,
		"/api/.env":        false,
		"/server-status/x": false,
		"/":                false,
		// Raw URL, as the old hook reads it: Bk-52 changes this after the switch.
		"/%2Eenv": false,
	} {
		if got := gate.IsTrap(url); got != want {
			t.Errorf("%q = %v", url, got)
		}
	}
}

func TestTheCountryGate(t *testing.T) {
	ru := []string{"RU"}
	for _, c := range []struct {
		name    string
		allowed []string
		url     string
		header  map[string]string
		want    int
	}{
		{"off without a list", nil, "/api/users", nil, http.StatusTeapot},
		{"no header on a gated path", ru, "/api/users", nil, http.StatusForbidden},
		{"allowed", ru, "/api/users", map[string]string{"CF-IPCountry": "RU"}, http.StatusTeapot},
		{"lower case allowed", ru, "/api/users", map[string]string{"CF-IPCountry": "ru"}, http.StatusTeapot},
		{"other country", ru, "/api/users", map[string]string{"CF-IPCountry": "US"}, http.StatusForbidden},
		{"second header", ru, "/api/users", map[string]string{"X-Country-Code": "RU"}, http.StatusTeapot},
		{"first header wins", ru, "/api/users", map[string]string{"CF-IPCountry": "US", "X-Country-Code": "RU"}, http.StatusForbidden},
		{"empty first header does not fall through", ru, "/api/users", map[string]string{"CF-IPCountry": "", "X-Country-Code": "RU"}, http.StatusForbidden},
		{"malformed", ru, "/api/users", map[string]string{"CF-IPCountry": "RUS"}, http.StatusForbidden},
		{"subscription is public", ru, "/sub/tok", nil, http.StatusTeapot},
		{"agents are public", ru, "/api/internal/nodes/me/status", nil, http.StatusTeapot},
		{"health is public", ru, "/health", nil, http.StatusTeapot},
		{"discovery is public", ru, "/api/auth/status", nil, http.StatusTeapot},
		{"discovery with a query is gated, as on the old side", ru, "/api/auth/status?x=1", nil, http.StatusForbidden},
		{"not an api route", ru, "/assets/x.js", nil, http.StatusTeapot},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newStand(c.allowed)
			w := s.do(c.url, "203.0.113.12", false, c.header)
			if w.Code != c.want {
				t.Fatalf("%d, want %d", w.Code, c.want)
			}
			if c.want == http.StatusForbidden && strings.TrimSpace(w.Body.String()) != `{"error":"GEO_BLOCKED"}` {
				t.Fatalf("body %s", w.Body)
			}
		})
	}
}

// Rule 6: with Redis away a route served here is refused; a request going on to
// the old backend passes, since its own hook still stands behind this one.
func TestRedisAway(t *testing.T) {
	s := newStand(nil)
	s.store.err = errors.New("redis away")
	if w := s.do("/api/own", "203.0.113.13", true, nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("own route: %d", w.Code)
	}
	if w := s.do("/api/users", "203.0.113.13", false, nil); w.Code != http.StatusTeapot {
		t.Fatalf("passed on: %d", w.Code)
	}
	if w := s.do("/.env", "203.0.113.13", false, nil); w.Code != http.StatusNotFound || w.Body.String() != gate.TrapBody {
		t.Fatalf("the trap answers the same: %d", w.Code)
	}
}

func TestOperatorReadBudgetIsSeparateFromWritesAndOtherOperators(t *testing.T) {
	store, clock := newStore(t)
	edge := gate.NewEdge(gate.EdgeOptions{
		Store: store, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ClientOf: func(*http.Request) string { return "192.0.2.1" },
	})
	do := func(method, admin string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h := edge.RouteLimits(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if gate.CountOperatorRead(w, r, admin) {
				w.WriteHeader(http.StatusOK)
			}
		}), func(*http.Request) bool { return true })
		h.ServeHTTP(w, httptest.NewRequest(method, "/api/users", nil))
		return w
	}
	for range 300 {
		if w := do("GET", "alice"); w.Code != 200 || w.Header().Get("X-RateLimit-Limit") != "300" {
			t.Fatalf("list request: %d, %v", w.Code, w.Header())
		}
	}
	if w := do("GET", "alice"); w.Code != 429 || w.Header().Get("Retry-After") != "60" {
		t.Fatalf("expected read refusal: %d, %v", w.Code, w.Header())
	}
	if w := do("POST", "alice"); w.Code != 200 || w.Header().Get("X-RateLimit-Remaining") != "99" {
		t.Fatal("reading lists consumed write budget")
	}
	if w := do("GET", "bob"); w.Code != 200 || w.Header().Get("X-RateLimit-Remaining") != "299" {
		t.Fatal("one operator blocked another on the same IP")
	}
	if w := do("GET", ""); w.Header().Get("X-RateLimit-Remaining") != "98" {
		t.Fatal("missing operator ID bypassed the IP limit")
	}
	clock.FastForward(time.Minute)
	if w := do("GET", "alice"); w.Code != 200 || w.Header().Get("X-RateLimit-Remaining") != "299" {
		t.Fatal("read budget did not reset")
	}
}

func TestTheLimit(t *testing.T) {
	s := newStand(nil)
	h := s.edge.Limit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	var last *httptest.ResponseRecorder
	for i := 0; i <= gate.LimitPerMinute; i++ {
		last = httptest.NewRecorder()
		h.ServeHTTP(last, httptest.NewRequest(http.MethodGet, "/x", nil))
		if i < gate.LimitPerMinute && last.Code != http.StatusTeapot {
			t.Fatalf("request %d: %d", i, last.Code)
		}
	}
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("over budget: %d", last.Code)
	}
	if got := strings.TrimSpace(last.Body.String()); got != `{"error":"RATE_LIMITED","message":"Rate limit exceeded, retry in 1 minute","retryAfterSeconds":60}` {
		t.Fatalf("body %s", got)
	}
	if last.Header().Get("Retry-After") != "60" || last.Header().Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("headers %v", last.Header())
	}
}

func TestRetryIn(t *testing.T) {
	for ttl, want := range map[time.Duration]string{
		500 * time.Millisecond:   "500 ms",
		time.Second:              "1 second",
		58400 * time.Millisecond: "58 seconds",
		60 * time.Second:         "1 minute",
		90 * time.Second:         "2 minutes",
	} {
		if got := gate.RetryIn(ttl); got != want {
			t.Errorf("%v = %q, want %q", ttl, got, want)
		}
	}
}

func TestEscapeMarkdown(t *testing.T) {
	if got := gate.EscapeMarkdown("a_b*c`d[e]"); got != "a\\_b\\*c\\`d\\[e\\]" {
		t.Fatalf("%q", got)
	}
}

// The trap's alert is the old backend's text to the character (security-gate.ts:158),
// an operator's chat filter may match it. Temporary in platform: the Alerts context
// takes it in C2 (bets/c0-skeleton.md) and this test goes with it.
func TestTheTrapAlertKeepsTheOldText(t *testing.T) {
	got := gate.TrapAlert("203.0.113.9", "/wp_admin/x*y", time.Hour)
	want := "🪤 *Honeypot triggered*\nip: `203.0.113.9`\npath: `/wp\\_admin/x\\*y`\nblacklisted for 3600s"
	if got != want {
		t.Fatalf("%q\nwant %q", got, want)
	}
}
