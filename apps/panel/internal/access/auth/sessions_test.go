package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

const sessionFixturePassword = "test-only password with spaces"

func seedOperator(t *testing.T, pg *pgxpool.Pool, factor *string, enabled bool) (uuid.UUID, string) {
	t.Helper()
	id, name := uuid.New(), "operator-"+newRow(t)
	hash, err := bcrypt.GenerateFromPassword([]byte(sessionFixturePassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(t.Context(), `INSERT INTO admin_users
		(id,username,password_hash,role,totp_secret,totp_enabled,created_at,updated_at)
		VALUES($1,$2,$3,'admin',$4,$5,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		id, name, string(hash), factor, enabled); err != nil {
		t.Fatal("could not seed synthetic administrator")
	}
	t.Cleanup(func() {
		if _, err := pg.Exec(context.Background(), "DELETE FROM admin_audit_events WHERE target_id=$1", id); err != nil {
			t.Error("could not remove synthetic sign-in audit rows")
		}
		if _, err := pg.Exec(context.Background(), "DELETE FROM admin_users WHERE id=$1", id); err != nil {
			t.Error("could not remove synthetic administrator")
		}
	})
	return id, name
}

func sessionTestMux(t *testing.T, pg *pgxpool.Pool, redisFixture *miniredis.Miniredis, at time.Time, cfg auth.SessionConfig) *http.ServeMux {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: redisFixture.Addr(), MaxRetries: -1, DialTimeout: time.Second})
	t.Cleanup(func() { _ = client.Close() })
	clock := kernel.FixedClock(at)
	store := auth.NewDBStore(pg, client)
	verifier := auth.NewVerifier([]byte(strings.Repeat("synthetic-key", 3)), store, clock, nil)
	if cfg.RecordLogin == nil {
		writer := journal.NewWriter(pg, client, clock, nil)
		cfg.RecordLogin = func(ctx context.Context, entry auth.LoginAudit) error {
			return writer.RecordLogin(ctx, journal.Login(entry))
		}
		cfg.LastSuccessfulLogin = writer.LastSuccessfulLogin
	} else if cfg.LastSuccessfulLogin == nil {
		cfg.LastSuccessfulLogin = func(context.Context, uuid.UUID) (*time.Time, error) { return nil, nil }
	}
	if cfg.RecordAccountChange == nil {
		cfg.RecordAccountChange = func(ctx context.Context, db auth.AccountAuditDB, change auth.AccountAudit) error {
			w := journal.NewWriter(db, client, clock, nil)
			self := journal.Party{Kind: "admin", ID: &change.AdminID, Label: change.AdminLabel}
			return w.Record(ctx, journal.Entry{Action: change.Action, Actor: self, Target: self, Outcome: change.Outcome, Refusal: change.Refusal})
		}
	}
	sessions, err := auth.NewSessions(store, verifier, cfg)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sessions.Register(mux, auth.SessionHTTPOptions{
		PublicOrigin: func(context.Context) (string, error) { return "https://public.example.invalid", nil },
		PathPrefix:   "/fixture", SecureCookie: true,
	})
	return mux
}

func operatorRequest(mux *http.ServeMux, method, path, peer string, data map[string]string, bearer, cookie string) *httptest.ResponseRecorder {
	var body string
	if data != nil {
		raw, _ := json.Marshal(data)
		body = string(raw)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = peer + ":3400"
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "iceslab_auth", Value: cookie})
	}
	out := httptest.NewRecorder()
	mux.ServeHTTP(out, req)
	return out
}

func sessionBody(t *testing.T, r *httptest.ResponseRecorder, want int) map[string]any {
	t.Helper()
	if r.Code != want {
		t.Fatalf("operator route returned %d, want %d", r.Code, want)
	}
	var result map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil {
		t.Fatal("operator route returned invalid JSON")
	}
	return result
}

func TestStandaloneOperatorSessionAndJournal(t *testing.T) {
	pg := testPool(t)
	id, name := seedOperator(t, pg, nil, false)
	cache := miniredis.RunT(t)
	at := time.Date(2026, 12, 4, 8, 15, 0, 341000000, time.UTC)
	mux := sessionTestMux(t, pg, cache, at, auth.SessionConfig{})
	const peer = "192.0.2.45"

	discovery := sessionBody(t, operatorRequest(mux, "GET", "/api/auth/status", peer, nil, "", ""), 200)
	panel := discovery["panel"].(map[string]any)
	if panel["publicUrl"] != "https://public.example.invalid" || panel["subscriptionPathPrefix"] != "/fixture" ||
		discovery["registration"].(map[string]any)["enabled"] != false {
		t.Fatal("wrong operator discovery settings")
	}
	login := func() string {
		t.Helper()
		out := operatorRequest(mux, "POST", "/api/auth/login", peer,
			map[string]string{"username": name, "password": sessionFixturePassword}, "", "")
		body := sessionBody(t, out, 200)
		token, _ := body["token"].(string)
		cookies := out.Result().Cookies()
		admin := body["admin"].(map[string]any)
		if token == "" || admin["id"] != id.String() || admin["username"] != name || len(admin) != 5 ||
			len(cookies) != 1 || cookies[0].Value != token || !cookies[0].HttpOnly || !cookies[0].Secure ||
			cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" || cookies[0].MaxAge != 86400 {
			t.Fatal("sign-in returned invalid claims, public projection or cookie")
		}
		return token
	}
	head, cookie := login(), login()
	if head == cookie {
		t.Fatal("repeated login minted the same session")
	}
	me := sessionBody(t, operatorRequest(mux, "GET", "/api/auth/me", peer, nil, "", cookie), 200)
	if me["id"] != id.String() || me["lastSuccessfulLoginAt"] != "2026-12-04T08:15:00.341Z" {
		t.Fatal("session profile lacks the recorded sign-in")
	}
	var auditRows int
	if err := pg.QueryRow(t.Context(), `SELECT count(*) FROM admin_audit_events WHERE actor_id=$1
		AND target_id=$1 AND action='auth.login' AND outcome='ok' AND source_network='192.0.2.0/24'`,
		id).Scan(&auditRows); err != nil || auditRows != 2 {
		t.Fatalf("successful sign-ins did not reach the journal with masked IP: %v", err)
	}

	cache.SetError("READONLY synthetic")
	stale := operatorRequest(mux, "POST", "/api/auth/logout", peer, nil, head, cookie)
	if stale.Code != 500 || len(stale.Result().Cookies()) != 0 {
		t.Fatal("failed Redis revocation appeared successful")
	}
	cache.SetError("")
	out := operatorRequest(mux, "POST", "/api/auth/logout", peer, nil, head, cookie)
	cookies := out.Result().Cookies()
	if out.Code != 204 || len(cookies) != 1 || cookies[0].MaxAge >= 0 || cookies[0].Path != "/" ||
		!cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("logout did not clear the matching session cookie")
	}
	for _, token := range []string{head, cookie} {
		refusal := sessionBody(t, operatorRequest(mux, "GET", "/api/auth/me", peer, nil, token, ""), 401)
		if refusal["message"] != "Signed out" {
			t.Fatal("logout did not revoke both distinct sessions")
		}
	}
}

func TestStandaloneOperatorTwoFactorAndReplay(t *testing.T) {
	pg := testPool(t)
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	id, name := seedOperator(t, pg, &secret, true)
	cache := miniredis.RunT(t)
	mux := sessionTestMux(t, pg, cache, time.Unix(59, 0).UTC(), auth.SessionConfig{})
	with := func(peer, code string) *httptest.ResponseRecorder {
		in := map[string]string{"username": name, "password": sessionFixturePassword}
		if code != "" {
			in["totpCode"] = code
		}
		return operatorRequest(mux, "POST", "/api/auth/login", peer, in, "", "")
	}
	required := sessionBody(t, with("192.0.2.61", ""), 401)
	if required["error"] != "TOTP_REQUIRED" || required["requires2fa"] != true {
		t.Fatal("second factor was not requested")
	}
	out := make(chan *httptest.ResponseRecorder, 2)
	var group sync.WaitGroup
	for _, peer := range []string{"192.0.2.62", "192.0.2.63"} {
		group.Go(func() { out <- with(peer, "287082") }) // RFC 6238 SHA1, six digits, at 59s
	}
	group.Wait()
	a, b := <-out, <-out
	if a.Code > b.Code {
		a, b = b, a
	}
	sessionBody(t, a, 200)
	if refusal := sessionBody(t, b, 401); refusal["error"] != "INVALID_TOTP" {
		t.Fatal("same code was accepted concurrently")
	}
	var spent int
	if err := pg.QueryRow(t.Context(), "SELECT totp_last_used_step FROM admin_users WHERE id=$1", id).Scan(&spent); err != nil || spent != 1 {
		t.Fatalf("the accepted step was not stored atomically: %v", err)
	}
	if _, err := pg.Exec(t.Context(), "UPDATE admin_users SET totp_secret=NULL WHERE id=$1", id); err != nil {
		t.Fatal("could not set malformed enrolled fixture")
	}
	if refusal := sessionBody(t, with("192.0.2.64", "287082"), 401); refusal["error"] != "INVALID_TOTP" {
		t.Fatal("a damaged enrolled factor allowed password-only sign-in")
	}
}

func TestStandaloneOperatorLoginLimitsAndMandatoryAudit(t *testing.T) {
	pg := testPool(t)
	id, name := seedOperator(t, pg, nil, false)
	cache := miniredis.RunT(t)
	var seen []auth.LoginAudit
	failAudit := false
	cfg := auth.SessionConfig{LockoutFailures: 2, RecordLogin: func(_ context.Context, entry auth.LoginAudit) error {
		if failAudit {
			return errors.New("synthetic journal failure")
		}
		seen = append(seen, entry)
		return nil
	}}
	mux := sessionTestMux(t, pg, cache, time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC), cfg)
	post := func(peer, username, password string) *httptest.ResponseRecorder {
		return operatorRequest(mux, "POST", "/api/auth/login", peer,
			map[string]string{"username": username, "password": password}, "", "")
	}
	const peer = "192.0.2.71"
	for range 2 {
		if out := sessionBody(t, post(peer, name, "wrong-test-password"), 401); out["error"] != "INVALID_CREDENTIALS" {
			t.Fatal("wrong password was not refused")
		}
	}
	lock := post(peer, strings.ToUpper(name), sessionFixturePassword)
	if out := sessionBody(t, lock, 429); out["error"] != "ACCOUNT_LOCKED" ||
		lock.Header().Get("Retry-After") != "300" || len(seen) != 2 ||
		seen[0].Locked || !seen[1].Locked || seen[1].AdminID == nil || *seen[1].AdminID != id {
		t.Fatal("existing account/IP lock or terminal refusal audit was not preserved")
	}

	const ratePeer = "192.0.2.72"
	for range 5 {
		sessionBody(t, post(ratePeer, name, sessionFixturePassword), 200)
	}
	limited := post(ratePeer, name, sessionFixturePassword)
	if out := sessionBody(t, limited, 429); out["error"] != "RATE_LIMITED" ||
		limited.Header().Get("Retry-After") != "60" || len(seen) != 7 {
		t.Fatal("per-IP window was not applied before credential checks")
	}
	if count, err := cache.Get("fastify-rate-limit-POST/api/auth/login-" + ratePeer); err != nil || count != "6" {
		t.Fatal("rate counter did not use Fastify's existing key")
	}

	failAudit = true
	refused := post("192.0.2.73", name, sessionFixturePassword)
	if out := sessionBody(t, refused, 500); out["token"] != nil || len(refused.Result().Cookies()) != 0 {
		t.Fatal("a login with an unavailable mandatory journal issued a session")
	}
}
