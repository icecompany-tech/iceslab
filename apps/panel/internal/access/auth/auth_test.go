package auth_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

const (
	testSecret = "test-secret-that-is-long-enough-for-the-panel"
	adminA     = "11111111-1111-4111-8111-111111111111"
)

type fakeStore struct {
	mu        sync.Mutex
	tokens    map[string]auth.TokenRow
	admins    map[string]auth.AdminRow
	state     auth.SessionState
	stateErr  error
	lookupErr error
	touched   chan string
	gotIssue  float64
}

func (f *fakeStore) TokenByHash(_ context.Context, hash string) (auth.TokenRow, bool, error) {
	r, ok := f.tokens[hash]
	return r, ok, f.lookupErr
}

func (f *fakeStore) TouchToken(_ context.Context, id string, _ time.Time) error {
	f.touched <- id
	return nil
}

func (f *fakeStore) AdminByID(_ context.Context, id string) (auth.AdminRow, bool, error) {
	r, ok := f.admins[id]
	return r, ok, f.lookupErr
}

func (f *fakeStore) SessionState(_ context.Context, _, _ string, issued float64) (auth.SessionState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gotIssue = issued
	return f.state, f.stateErr
}

func newVerifier(now time.Time) (*auth.Verifier, *fakeStore) {
	f := &fakeStore{
		tokens:  map[string]auth.TokenRow{},
		admins:  map[string]auth.AdminRow{adminA: {ID: adminA, Role: "admin"}},
		touched: make(chan string, 4),
	}
	return auth.NewVerifier([]byte(testSecret), f, kernel.FixedClock(now), nil), f
}

func sign(t *testing.T, header, payload map[string]any, secret string) string {
	t.Helper()
	enc := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	body := enc(header) + "." + enc(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func goodClaims(now time.Time) map[string]any {
	return map[string]any{
		"sub": adminA, "role": "admin", "jti": "jti-1",
		"iat": now.Unix() - 10, "iatMs": now.UnixMilli() - 10000, "exp": now.Unix() + 3600,
	}
}

func hs256() map[string]any { return map[string]any{"alg": "HS256", "typ": "JWT"} }

func bearer(tok string) auth.Credentials { return auth.Credentials{Authorization: "Bearer " + tok} }

func TestASessionPasses(t *testing.T) {
	now := time.Now()
	v, _ := newVerifier(now)
	p, r := v.Verify(context.Background(), bearer(sign(t, hs256(), goodClaims(now), testSecret)))
	if r != nil {
		t.Fatalf("refused: %v", r)
	}
	if p.AdminID != adminA || p.Role != "admin" || p.Token != nil {
		t.Fatalf("%+v", p)
	}
}

func TestRefusalsCarryTheOldWords(t *testing.T) {
	now := time.Now()
	mutate := func(f func(m map[string]any)) string {
		m := goodClaims(now)
		f(m)
		return sign(t, hs256(), m, testSecret)
	}
	const invalid = "Missing or invalid token"
	cases := map[string]struct {
		creds   auth.Credentials
		message string
	}{
		"nothing":                   {auth.Credentials{}, invalid},
		"not a jwt":                 {bearer("abc"), invalid},
		"wrong secret":              {bearer(sign(t, hs256(), goodClaims(now), "another-secret-that-is-long-enough-too")), invalid},
		"other alg":                 {bearer(sign(t, map[string]any{"alg": "HS512"}, goodClaims(now), testSecret)), invalid},
		"alg none":                  {bearer(sign(t, map[string]any{"alg": "none"}, goodClaims(now), testSecret)), invalid},
		"expired":                   {bearer(mutate(func(m map[string]any) { m["exp"] = now.Unix() - 1 })), invalid},
		"not yet":                   {bearer(mutate(func(m map[string]any) { m["nbf"] = now.Unix() + 60 })), invalid},
		"sub not a uuid":            {bearer(mutate(func(m map[string]any) { m["sub"] = "root" })), invalid},
		"no jti":                    {bearer(mutate(func(m map[string]any) { delete(m, "jti") })), invalid},
		"empty jti":                 {bearer(mutate(func(m map[string]any) { m["jti"] = "" })), invalid},
		"unknown admin":             {bearer(mutate(func(m map[string]any) { m["sub"] = "22222222-2222-4222-8222-222222222222" })), "Admin no longer exists"},
		"three parts in the header": {auth.Credentials{Authorization: "Bearer a b"}, invalid},
		// A bad Bearer does not fall back to a good cookie (index.js:297).
		"bad bearer, good cookie": {auth.Credentials{Authorization: "Bearer abc", Cookie: sign(t, hs256(), goodClaims(now), testSecret)}, invalid},
		"unknown icp token":       {bearer("icp_unknown"), invalid},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			v, _ := newVerifier(now)
			_, r := v.Verify(context.Background(), c.creds)
			if r == nil {
				t.Fatal("passed")
			}
			if auth.StatusOf(r) != 401 || r.Code != "UNAUTHORIZED" || r.Message != c.message {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestAnOtherSchemeHeaderFallsToTheCookie(t *testing.T) {
	now := time.Now()
	v, _ := newVerifier(now)
	_, r := v.Verify(context.Background(), auth.Credentials{Authorization: "Basic abc", Cookie: sign(t, hs256(), goodClaims(now), testSecret)})
	if r != nil {
		t.Fatalf("refused: %v", r)
	}
}

func TestPostgresLookupFailures(t *testing.T) {
	now := time.Now()
	for _, c := range []auth.Credentials{bearer("icp_fixture"), bearer(sign(t, hs256(), goodClaims(now), testSecret))} {
		v, f := newVerifier(now)
		f.lookupErr = errors.New("fixture database diagnostic")
		_, refusal := v.Verify(context.Background(), c)
		if refusal == nil || auth.StatusOf(refusal) != 500 || refusal.Code != "INTERNAL_ERROR" || refusal.Message != "Internal server error" {
			t.Fatalf("unexpected lookup refusal: %v", refusal)
		}
	}
}

func TestRevocation(t *testing.T) {
	now := time.Now()
	tok := sign(t, hs256(), goodClaims(now), testSecret)
	for name, c := range map[string]struct {
		state   auth.SessionState
		err     error
		status  int
		code    string
		message string
	}{
		"signed out": {auth.SessionSignedOut, nil, 401, "UNAUTHORIZED", "Signed out"},
		"ended":      {auth.SessionEnded, nil, 401, "UNAUTHORIZED", "Session ended by a password change"},
		"redis away": {auth.SessionLive, errors.New("timeout"), 503, "AUTH_UNAVAILABLE", "Session check unavailable, try again"},
	} {
		t.Run(name, func(t *testing.T) {
			v, f := newVerifier(now)
			f.state, f.stateErr = c.state, c.err
			_, r := v.Verify(context.Background(), bearer(tok))
			if r == nil || auth.StatusOf(r) != c.status || r.Code != c.code || r.Message != c.message {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestIssuedAtFallsBackToIat(t *testing.T) {
	now := time.Now()
	v, f := newVerifier(now)
	m := goodClaims(now)
	delete(m, "iatMs")
	if _, r := v.Verify(context.Background(), bearer(sign(t, hs256(), m, testSecret))); r != nil {
		t.Fatal(r)
	}
	if want := float64((now.Unix() - 10) * 1000); f.gotIssue != want {
		t.Fatalf("issued = %v, want %v", f.gotIssue, want)
	}
}

func TestADeletedAdminIsRefused(t *testing.T) {
	now := time.Now()
	v, f := newVerifier(now)
	f.admins[adminA] = auth.AdminRow{ID: adminA, Role: "admin", Deleted: true}
	_, r := v.Verify(context.Background(), bearer(sign(t, hs256(), goodClaims(now), testSecret)))
	if r == nil || r.Message != "Admin no longer exists" {
		t.Fatalf("%+v", r)
	}
}

func tokenHash(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func TestAnAPIToken(t *testing.T) {
	now := time.Now()
	v, f := newVerifier(now)
	f.tokens[tokenHash("icp_abc")] = auth.TokenRow{ID: "t1", Name: "bot", Scopes: []string{"users:read"}, AdminID: adminA}
	p, r := v.Verify(context.Background(), bearer("icp_abc"))
	if r != nil {
		t.Fatal(r)
	}
	if p.Token == nil || p.Token.ID != "t1" || p.AdminID != adminA || p.Role != "admin" {
		t.Fatalf("%+v", p)
	}
	if !p.Allows("users:read") || p.Allows("nodes:write") {
		t.Fatalf("scopes %+v", p.Token)
	}
	select {
	case id := <-f.touched:
		if id != "t1" {
			t.Fatalf("touched %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("a token never used was not touched")
	}
}

func TestATokenUsedAMomentAgoIsNotWrittenAgain(t *testing.T) {
	now := time.Now()
	v, f := newVerifier(now)
	f.tokens[tokenHash("icp_abc")] = auth.TokenRow{ID: "t1", LastUsed: now.Add(-59 * time.Second), HasLast: true}
	if _, r := v.Verify(context.Background(), bearer("icp_abc")); r != nil {
		t.Fatal(r)
	}
	select {
	case <-f.touched:
		t.Fatal("touched within the minute")
	case <-time.After(50 * time.Millisecond):
	}
}

// session_tokens_test.go was signed by the old backend's own library
// (@fastify/jwt over fast-jwt, testdata/session-tokens.mjs), so a token issued
// there is taken here and the other way round is not assumed.
func TestTokensSignedByTheOldLibrary(t *testing.T) {
	var cases []struct {
		Name   string `json:"name"`
		Secret string `json:"secret"`
		Token  string `json:"token"`
		NowMs  int64  `json:"nowMs"`
		Valid  bool   `json:"valid"`
	}
	if err := json.Unmarshal([]byte(sessionTokensJSON), &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			v, _ := newVerifier(time.UnixMilli(c.NowMs))
			_, refusal := v.Verify(context.Background(), bearer(c.Token))
			if (refusal == nil) != c.Valid {
				t.Fatalf("refusal = %v, the old library says valid = %v", refusal, c.Valid)
			}
		})
	}
}
