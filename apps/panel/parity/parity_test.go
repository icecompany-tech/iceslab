// Package parity_test asks the same thing of the old backend directly and through
// `iceslab api`, and compares the answers: the finish gates of C0
// (docs/plan/blackhole/bets/c0-skeleton.md). It needs both running, against one
// database and one Redis:
//
//	old backend: TRUST_PROXY_HOPS=1, ADMIN_ALLOWED_COUNTRIES=DE
//	iceslab api: API_TRUST_PROXY_HOPS=<PARITY_API_HOPS>, ADMIN_ALLOWED_COUNTRIES=DE, ICESLAB_EDGE_PROBE=1
//
//	PARITY_TS, PARITY_API      the two base URLs
//	PARITY_API_HOPS            1 (install by IP) or 2 (install with a domain)
//	PARITY_DATABASE_URL        for the rows no route can make
//	PARITY_JWT_SECRET          for the tokens no route can make
//
// Without them it skips: unlike the unit tests it needs a running panel.
package parity_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	nginxAddress = "172.18.0.5"
	allowed      = "DE"
	adminName    = "parity-admin"
	adminPass    = "Parity-Pass-12345678!"
	probePath    = "/api/blackhole/edge-probe/whoami"
	authedPath   = "/api/auth/me"
)

type stand struct {
	ts, api string
	hops    int
	secret  string
	db      *pgxpool.Pool
	client  *http.Client
	token   string
	adminID string
}

// A public address no earlier run used, so bans and budgets start clean.
var nextAddress atomic.Uint32

func freshClient() string {
	n := nextAddress.Add(1)
	return fmt.Sprintf("45.%d.%d.%d", 33+(n>>16)%200, (n>>8)&0xff, n&0xff)
}

func newStand(t *testing.T) *stand {
	t.Helper()
	get := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			t.Skipf("%s is not set: this test needs a running panel", name)
		}
		return v
	}
	s := &stand{
		ts:     strings.TrimRight(get("PARITY_TS"), "/"),
		api:    strings.TrimRight(get("PARITY_API"), "/"),
		secret: get("PARITY_JWT_SECRET"),
		client: &http.Client{
			Timeout: 3 * time.Minute,
			// The transport as it comes would add gzip by itself and hide a
			// difference; a redirect is an answer to compare, not to follow.
			Transport:     &http.Transport{DisableCompression: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	hops, err := strconv.Atoi(get("PARITY_API_HOPS"))
	if err != nil || (hops != 1 && hops != 2) {
		t.Fatalf("PARITY_API_HOPS = %q", os.Getenv("PARITY_API_HOPS"))
	}
	s.hops = hops
	pool, err := pgxpool.New(context.Background(), get("PARITY_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s.db = pool
	s.signIn(t)
	return s
}

func (s *stand) signIn(t *testing.T) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": adminName, "password": adminPass})
	reg := s.ask(t, s.ts, http.MethodPost, "/api/auth/register", freshClient(), map[string]string{"Content-Type": "application/json"}, body)
	if reg.status != http.StatusCreated && reg.status != http.StatusForbidden && reg.status != http.StatusConflict {
		t.Fatalf("register: %d %s", reg.status, reg.body)
	}
	login := s.ask(t, s.ts, http.MethodPost, "/api/auth/login", freshClient(), map[string]string{"Content-Type": "application/json"}, body)
	if login.status != http.StatusOK {
		t.Fatalf("login: %d %s", login.status, login.body)
	}
	var out struct {
		Token string `json:"token"`
		Admin struct {
			ID string `json:"id"`
		} `json:"admin"`
	}
	if err := json.Unmarshal(login.body, &out); err != nil {
		t.Fatal(err)
	}
	s.token, s.adminID = out.Token, out.Admin.ID
}

type answer struct {
	status int
	header http.Header
	body   []byte
}

// chain is X-Forwarded-For as it reaches a process with this many hops in front.
func chain(hops int, client string) string {
	if hops == 2 {
		return client + ", " + nginxAddress
	}
	return client
}

func (s *stand) ask(t *testing.T, base, method, path, client string, headers map[string]string, body []byte) answer {
	t.Helper()
	req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	hops := 1
	if base == s.api {
		hops = s.hops
	}
	req.Host = "panel.parity.test"
	req.Header.Set("User-Agent", "parity")
	req.Header.Set("X-Forwarded-For", chain(hops, client))
	req.Header.Set("X-Real-IP", nginxAddress)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Cf-Ipcountry", allowed)
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	res, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, base+path, err)
	}
	defer func() { _ = res.Body.Close() }()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{res.StatusCode, res.Header, got}
}

// Named differences: the clock, and the two hop-by-hop headers, which belong to the
// connection and which nginx in front drops anyway. A session cookie's token is
// masked below.
var ignoredHeaders = []string{"Date", "Connection", "Keep-Alive"}

var tokenInCookie = regexp.MustCompile(`iceslab_auth=[^;]+`)

func comparableHeaders(h http.Header) map[string][]string {
	out := map[string][]string{}
	for k, v := range h {
		if slices.Contains(ignoredHeaders, k) {
			continue
		}
		// Go's server does not write a length on a 204, nginx in front answers one
		// the same with or without it.
		if k == "Content-Length" && len(v) == 1 && v[0] == "0" {
			continue
		}
		if k == "Set-Cookie" {
			v = slices.Clone(v)
			for i := range v {
				v[i] = tokenInCookie.ReplaceAllString(v[i], "iceslab_auth=<token>")
			}
		}
		out[k] = v
	}
	return out
}

func same(t *testing.T, name string, direct, through answer) {
	t.Helper()
	if direct.status != through.status {
		t.Errorf("%s: status %d directly, %d through api", name, direct.status, through.status)
	}
	if !bytes.Equal(direct.body, through.body) {
		t.Errorf("%s: body differs\n direct:  %.300s\n through: %.300s", name, direct.body, through.body)
	}
	d, g := comparableHeaders(direct.header), comparableHeaders(through.header)
	for k, v := range d {
		if k == "X-Ratelimit-Reset" || k == "Retry-After" {
			if _, ok := g[k]; !ok {
				t.Errorf("%s: %s missing through api", name, k)
			}
			continue // a second may tick between the two
		}
		if !slices.Equal(v, g[k]) {
			t.Errorf("%s: header %s = %v directly, %v through api", name, k, v, g[k])
		}
	}
	for k, v := range g {
		if _, ok := d[k]; !ok {
			t.Errorf("%s: header %s = %v through api only", name, k, v)
		}
	}
}

// Every nginx location, by the template's lines.
func TestEveryNginxPlaceAnswersTheSame(t *testing.T) {
	s := newStand(t)
	auth := map[string]string{"Authorization": "Bearer " + s.token}
	cases := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
		body    []byte
	}{
		{"/api/ public", http.MethodGet, "/api/auth/status", nil, nil},
		{"/api/ no token", http.MethodGet, authedPath, nil, nil},
		{"/api/ with a token", http.MethodGet, "/api/auth/me?x=1;y=2&z=%20", auth, nil},
		{"/api/ unknown", http.MethodGet, "/api/a%2Fb//c/../nothing?q=%D0%B9", nil, nil},
		{"/api/ bad json", http.MethodPost, "/api/auth/login", map[string]string{"Content-Type": "application/json"}, []byte("{not json")},
		{"/api/ preflight", http.MethodOptions, "/api/auth/login", map[string]string{"Origin": "https://panel.parity.test", "Access-Control-Request-Method": "POST"}, nil},
		{"/api/ head", http.MethodHead, "/api/auth/status", nil, nil},
		{"/api/ compressed", http.MethodGet, "/api/auth/status", map[string]string{"Accept-Encoding": "gzip"}, nil},
		{"geo upload no token", http.MethodPost, "/api/geo-sets/upload", nil, []byte("x")},
		{"geo file no token", http.MethodGet, "/api/geo-sets/00000000-0000-4000-8000-000000000000/file", nil, nil},
		{"preview no token", http.MethodGet, "/api/settings/subscription/preview/abc", nil, nil},
		{"preview unknown", http.MethodGet, "/api/settings/subscription/preview/abc", auth, nil},
		{"bootstrap unknown", http.MethodGet, "/api/internal/bootstrap/unknown-token", nil, nil},
		{"by-subscription-token no token", http.MethodGet, "/api/users/by-subscription-token/unknown", nil, nil},
		{"/sub unknown", http.MethodGet, "/sub/unknown-token", nil, nil},
		{"/sub unknown, a client's user agent", http.MethodGet, "/sub/unknown-token", map[string]string{"User-Agent": "v2rayN/7"}, nil},
		{"/health", http.MethodGet, "/health", map[string]string{"X-Forwarded-For": "", "X-Real-IP": "", "X-Forwarded-Proto": ""}, nil},
		{"/admin no session", http.MethodGet, "/admin/queues/", nil, nil},
		{"/admin with a session", http.MethodGet, "/admin/queues/", map[string]string{"Cookie": "iceslab_auth=" + s.token}, nil},
		{"/admin a path it does not have", http.MethodGet, "/admin/nothing", nil, nil},
		{"the prefix of the probe, while it is not a route of the old backend", http.MethodGet, "/api/blackhole-not-a-route", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			same(t, c.name,
				s.ask(t, s.ts, c.method, c.path, freshClient(), c.headers, c.body),
				s.ask(t, s.api, c.method, c.path, freshClient(), c.headers, c.body))
		})
	}
}

func multipartBody(t *testing.T, size int) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.SetBoundary("parityboundary"); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("kind", "geoip"); err != nil {
		t.Fatal(err)
	}
	f, err := w.CreateFormFile("file", "parity.dat")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes(), w.FormDataContentType()
}

func TestAGeoFileOfTheLimitsSizePasses(t *testing.T) {
	s := newStand(t)
	// nginx.conf.template:149, client_max_body_size 65m. Junk, which the panel
	// refuses after reading it: the same words at the same size is what counts.
	for _, mb := range []int{1, 64, 65} {
		body, contentType := multipartBody(t, mb<<20-1024)
		headers := map[string]string{"Authorization": "Bearer " + s.token, "Content-Type": contentType}
		same(t, fmt.Sprintf("%d MiB", mb),
			s.ask(t, s.ts, http.MethodPost, "/api/geo-sets/upload", freshClient(), headers, body),
			s.ask(t, s.api, http.MethodPost, "/api/geo-sets/upload", freshClient(), headers, body))
	}
}

// Bk-165: one answer whichever side gives it, and a ban by one holds for the other.
func TestTheGatesGiveOneAnswer(t *testing.T) {
	s := newStand(t)
	t.Run("trap", func(t *testing.T) {
		origin := map[string]string{"Origin": "https://panel.parity.test"}
		for _, path := range []string{"/.env", "/wp-admin/x", "/.git/config", "/PHPMYADMIN/"} {
			same(t, path,
				s.ask(t, s.ts, http.MethodGet, path, freshClient(), origin, nil),
				s.ask(t, s.api, http.MethodGet, path, freshClient(), origin, nil))
		}
	})
	t.Run("a ban by the old backend holds here, and the answers match", func(t *testing.T) {
		ip := freshClient()
		s.ask(t, s.ts, http.MethodGet, "/.env", ip, nil, nil)
		same(t, "banned", s.ask(t, s.ts, http.MethodGet, "/api/auth/status", ip, nil, nil), s.ask(t, s.api, http.MethodGet, "/api/auth/status", ip, nil, nil))
		if got := s.ask(t, s.api, http.MethodGet, probePath, ip, nil, nil); got.status != http.StatusForbidden {
			t.Errorf("own route: %d %s", got.status, got.body)
		}
	})
	t.Run("a ban here holds for the old backend", func(t *testing.T) {
		ip := freshClient()
		s.ask(t, s.api, http.MethodGet, "/.env", ip, nil, nil)
		if got := s.ask(t, s.ts, http.MethodGet, "/api/auth/status", ip, nil, nil); got.status != http.StatusForbidden {
			t.Errorf("%d %s", got.status, got.body)
		}
	})
	t.Run("a country", func(t *testing.T) {
		for name, headers := range map[string]map[string]string{
			"forbidden":     {"Cf-Ipcountry": "RU"},
			"second header": {"Cf-Ipcountry": "", "X-Country-Code": "RU"},
			"none":          {"Cf-Ipcountry": ""},
			"lower":         {"Cf-Ipcountry": "de"},
		} {
			for _, path := range []string{authedPath, "/api/auth/status", "/sub/unknown", "/health"} {
				same(t, name+" "+path,
					s.ask(t, s.ts, http.MethodGet, path, freshClient(), headers, nil),
					s.ask(t, s.api, http.MethodGet, path, freshClient(), headers, nil))
			}
		}
	})
}

func remaining(t *testing.T, a answer) int {
	t.Helper()
	n, err := strconv.Atoi(a.header.Get("X-Ratelimit-Remaining"))
	if err != nil {
		t.Fatalf("no budget in the answer: %d %v", a.status, a.header)
	}
	return n
}

// Bk-165, Bk-160: the budget is one, and a passed request is counted once.
func TestTheBudget(t *testing.T) {
	s := newStand(t)
	t.Run("through api a passed request spends one, as directly", func(t *testing.T) {
		direct, through := freshClient(), freshClient()
		for i := range 101 {
			d := s.ask(t, s.ts, http.MethodGet, "/api/auth/status", direct, nil, nil)
			g := s.ask(t, s.api, http.MethodGet, "/api/auth/status", through, nil, nil)
			same(t, fmt.Sprintf("request %d", i+1), d, g)
		}
	})
	t.Run("own routes and passed ones spend one budget", func(t *testing.T) {
		ip := freshClient()
		for range 10 {
			if got := s.ask(t, s.api, http.MethodGet, probePath, ip, map[string]string{"Authorization": "Bearer " + s.token}, nil); got.status != http.StatusOK {
				t.Fatalf("%d %s", got.status, got.body)
			}
		}
		if got := remaining(t, s.ask(t, s.ts, http.MethodGet, "/api/auth/status", ip, nil, nil)); got != 89 {
			t.Fatalf("remaining = %d after 10 on the probe and 1 here", got)
		}
		if got := remaining(t, s.ask(t, s.api, http.MethodGet, probePath, ip, map[string]string{"Authorization": "Bearer " + s.token}, nil)); got != 88 {
			t.Fatalf("remaining = %d", got)
		}
	})
	t.Run("over the budget the probe answers as the old backend does", func(t *testing.T) {
		ip := freshClient()
		for range 100 {
			s.ask(t, s.api, http.MethodGet, probePath, ip, nil, nil)
		}
		own := s.ask(t, s.api, http.MethodGet, probePath, ip, nil, nil)
		theirs := s.ask(t, s.ts, http.MethodGet, "/api/auth/status", ip, nil, nil)
		if own.status != http.StatusTooManyRequests || theirs.status != http.StatusTooManyRequests {
			t.Fatalf("%d, %d", own.status, theirs.status)
		}
		var o, g map[string]any
		if err := json.Unmarshal(own.body, &o); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(theirs.body, &g); err != nil {
			t.Fatal(err)
		}
		if o["error"] != g["error"] || len(o) != len(g) {
			t.Fatalf("own %v, theirs %v", o, g)
		}
	})
}

// Bk-160: a forged header moves neither the budget nor the journal's network.
func TestAForgedAddressMovesNothing(t *testing.T) {
	s := newStand(t)
	real := freshClient()
	forged := "9.9.9.9, 8.8.8.8, " + chain(s.hops, real)
	headers := map[string]string{"X-Forwarded-For": forged}
	first := remaining(t, s.ask(t, s.api, http.MethodGet, "/api/auth/status", real, nil, nil))
	second := remaining(t, s.ask(t, s.api, http.MethodGet, "/api/auth/status", real, headers, nil))
	if second != first-1 {
		t.Fatalf("remaining %d then %d: the forged request was counted elsewhere", first, second)
	}

	username := "parity-unknown-" + uuid.NewString()[:8]
	body, _ := json.Marshal(map[string]string{"username": username, "password": "wrong"})
	got := s.ask(t, s.api, http.MethodPost, "/api/auth/login", real, map[string]string{"X-Forwarded-For": forged, "Content-Type": "application/json"}, body)
	if got.status != http.StatusUnauthorized {
		t.Fatalf("%d %s", got.status, got.body)
	}
	parts := strings.Split(real, ".")
	want := strings.Join(parts[:3], ".") + ".0/24"
	count := func(network string) int {
		var n int
		if err := s.db.QueryRow(context.Background(),
			`SELECT count(*) FROM admin_audit_events WHERE action = 'auth.login' AND actor_kind = 'anonymous' AND source_network = $1`, network).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for range 40 {
		if count(want) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if count(want) == 0 {
		t.Fatalf("no refused sign-in in the journal under %s", want)
	}
	for _, network := range []string{"9.9.9.0/24", "8.8.8.0/24"} {
		if n := count(network); n != 0 {
			t.Fatalf("the journal took the forged %s: %d rows", network, n)
		}
	}
}

func hs256(t *testing.T, claims map[string]any, secret string) string {
	t.Helper()
	enc := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	head := enc(map[string]string{"alg": "HS256", "typ": "JWT"}) + "." + enc(claims)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(head))
	return head + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// The check of who is calling: the old route and the probe refuse alike.
func TestTheCheckRefusesAsTheOldBackendDoes(t *testing.T) {
	s := newStand(t)
	ctx := context.Background()
	claims := func(sub string, edit func(map[string]any)) string {
		now := time.Now()
		m := map[string]any{"sub": sub, "role": "admin", "jti": uuid.NewString(), "iat": now.Unix(), "iatMs": now.UnixMilli(), "exp": now.Unix() + 3600}
		if edit != nil {
			edit(m)
		}
		return hs256(t, m, s.secret)
	}
	login := func() string {
		body, _ := json.Marshal(map[string]string{"username": adminName, "password": adminPass})
		got := s.ask(t, s.ts, http.MethodPost, "/api/auth/login", freshClient(), map[string]string{"Content-Type": "application/json"}, body)
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(got.body, &out); err != nil || out.Token == "" {
			t.Fatalf("login: %d %s", got.status, got.body)
		}
		return out.Token
	}

	deleted := uuid.NewString()
	if _, err := s.db.Exec(ctx, `INSERT INTO admin_users (id, username, password_hash, updated_at, deleted_at) VALUES ($1, $2, 'x', now(), now())`, deleted, "parity-deleted-"+deleted[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM admin_users WHERE id = $1`, deleted) })

	signedOut := login()
	if got := s.ask(t, s.ts, http.MethodPost, "/api/auth/logout", freshClient(), map[string]string{"Authorization": "Bearer " + signedOut}, nil); got.status != http.StatusNoContent {
		t.Fatalf("logout: %d %s", got.status, got.body)
	}

	cases := map[string]string{
		"a good session":         login(),
		"signed out":             signedOut,
		"expired":                claims(s.adminID, func(m map[string]any) { m["exp"] = time.Now().Unix() - 10 }),
		"not yet":                claims(s.adminID, func(m map[string]any) { m["nbf"] = time.Now().Unix() + 600 }),
		"no jti":                 claims(s.adminID, func(m map[string]any) { delete(m, "jti") }),
		"sub not a uuid":         claims("root", nil),
		"unknown admin":          claims(uuid.NewString(), nil),
		"deleted admin":          claims(deleted, nil),
		"another secret":         hs256(t, map[string]any{"sub": s.adminID, "jti": "x", "exp": time.Now().Unix() + 60}, "another-secret-that-is-long-enough-too"),
		"not a token":            "abc",
		"an unknown api token":   "icp_unknown",
		"no iatMs, falls to iat": claims(s.adminID, func(m map[string]any) { delete(m, "iatMs") }),
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			compareCheck(t, s, map[string]string{"Authorization": "Bearer " + token})
		})
	}
	t.Run("by the cookie", func(t *testing.T) {
		compareCheck(t, s, map[string]string{"Cookie": "iceslab_auth=" + login()})
	})
	t.Run("a bad bearer does not fall to a good cookie", func(t *testing.T) {
		compareCheck(t, s, map[string]string{"Authorization": "Bearer abc", "Cookie": "iceslab_auth=" + login()})
	})
	t.Run("an api token", func(t *testing.T) {
		blob := make([]byte, 24)
		if _, err := rand.Read(blob); err != nil {
			t.Fatal(err)
		}
		plain := "icp_" + hex.EncodeToString(blob)
		sum := sha256.Sum256([]byte(plain))
		id := uuid.NewString()
		if _, err := s.db.Exec(ctx, `INSERT INTO api_tokens (id, name, token_hash, scopes, created_by_admin_id) VALUES ($1, 'parity', $2, '["*"]', $3)`, id, hex.EncodeToString(sum[:]), s.adminID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM api_tokens WHERE id = $1`, id) })
		compareCheck(t, s, map[string]string{"Authorization": "Bearer " + plain})
	})

	// Last: it ends every session of the admin, the stand's own among them.
	t.Run("after a password change", func(t *testing.T) {
		before := login()
		time.Sleep(5 * time.Millisecond)
		change := func(current, next string) {
			body, _ := json.Marshal(map[string]string{"currentPassword": current, "newPassword": next})
			got := s.ask(t, s.ts, http.MethodPut, "/api/auth/password", freshClient(), map[string]string{"Authorization": "Bearer " + before, "Content-Type": "application/json"}, body)
			if got.status >= http.StatusMultipleChoices {
				t.Fatalf("password change: %d %s", got.status, got.body)
			}
		}
		change(adminPass, adminPass+"x")
		compareCheck(t, s, map[string]string{"Authorization": "Bearer " + before})
		// Back, so the next run signs in with the same words.
		if _, err := s.db.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"username": adminName, "password": adminPass + "x"})
		again := s.ask(t, s.ts, http.MethodPost, "/api/auth/login", freshClient(), map[string]string{"Content-Type": "application/json"}, body)
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(again.body, &out); err != nil || out.Token == "" {
			t.Fatalf("login: %d %s", again.status, again.body)
		}
		revert, _ := json.Marshal(map[string]string{"currentPassword": adminPass + "x", "newPassword": adminPass})
		if got := s.ask(t, s.ts, http.MethodPut, "/api/auth/password", freshClient(), map[string]string{"Authorization": "Bearer " + out.Token, "Content-Type": "application/json"}, revert); got.status >= http.StatusMultipleChoices {
			t.Fatalf("password back: %d %s", got.status, got.body)
		}
	})
}

// compareCheck asks an old protected route and the probe with the same credentials:
// a refusal has to match to the byte, a pass has to be a pass on both.
func compareCheck(t *testing.T, s *stand, headers map[string]string) {
	t.Helper()
	direct := s.ask(t, s.ts, http.MethodGet, authedPath, freshClient(), headers, nil)
	through := s.ask(t, s.api, http.MethodGet, probePath, freshClient(), headers, nil)
	if direct.status != through.status {
		t.Fatalf("status %d on the old route (%s), %d on the probe (%s)", direct.status, direct.body, through.status, through.body)
	}
	if direct.status == http.StatusOK {
		return
	}
	var d, g map[string]any
	if err := json.Unmarshal(direct.body, &d); err != nil {
		t.Fatalf("%s: %v", direct.body, err)
	}
	if err := json.Unmarshal(through.body, &g); err != nil {
		t.Fatalf("%s: %v", through.body, err)
	}
	if fmt.Sprint(d) != fmt.Sprint(g) {
		t.Fatalf("old route %s, probe %s", direct.body, through.body)
	}
}

func TestMain(m *testing.M) {
	blob := make([]byte, 3)
	if _, err := rand.Read(blob); err == nil {
		// Start somewhere a past run did not, the keys outlive it.
		nextAddress.Store(uint32(blob[0])<<16 | uint32(blob[1])<<8 | uint32(blob[2]))
	}
	os.Exit(m.Run())
}
