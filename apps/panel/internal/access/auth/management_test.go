package auth_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

const accountPeer = "192.0.2.109"
const newAccountPassword = "test-only changed password"

func accountAt() time.Time { return time.Date(2026, 12, 4, 9, 0, 2, 0, time.UTC) }

func accountLogin(t *testing.T, mux *http.ServeMux, username, password string) string {
	t.Helper()
	result := sessionBody(t, operatorRequest(mux, "POST", "/api/auth/login", accountPeer, map[string]string{
		"username": username, "password": password,
	}, "", ""), 200)
	value, ok := result["token"].(string)
	if !ok || value == "" {
		t.Fatal("missing fixture token")
	}
	return value
}

// The public migration supplies the table shapes. The dedicated schema
// keeps this bootstrap test empty even when another package seeds operators.
func operatorBootstrapPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	root := testPool(t)
	name := "operator_bootstrap_" + newRow(t)
	schema := pgx.Identifier{name}.Sanitize()
	if _, err := root.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal("could not create isolated bootstrap schema")
	}
	t.Cleanup(func() {
		if _, err := root.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error("could not remove isolated bootstrap schema")
		}
	})
	for _, table := range []string{"admin_users", "admin_audit_events"} {
		if _, err := root.Exec(t.Context(), "CREATE TABLE "+schema+"."+table+" (LIKE public."+table+" INCLUDING ALL)"); err != nil {
			t.Fatal("could not copy migration-created table into bootstrap schema")
		}
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("PANEL_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("invalid dedicated test database configuration")
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = name + ",public"
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal("could not connect to isolated bootstrap schema")
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestOperatorBootstrapIsSerializedAndAudited(t *testing.T) {
	pg := operatorBootstrapPool(t)
	cache := miniredis.RunT(t)
	at := accountAt()
	usernameA, usernameB := "bootstrap-"+newRow(t), "bootstrap-"+newRow(t)

	failedMux := sessionTestMux(t, pg, cache, at, auth.SessionConfig{
		RecordAccountChange: func(context.Context, auth.AccountAuditDB, auth.AccountAudit) error {
			return errors.New("unavailable fixture audit")
		},
	})
	makeRequest := func(mux *http.ServeMux, username string) (int, map[string]string) {
		r := operatorRequest(mux, "POST", "/api/auth/register", accountPeer, map[string]string{"username": username, "password": sessionFixturePassword}, "", "")
		fields := map[string]string{}
		_ = json.Unmarshal(r.Body.Bytes(), &fields)
		return r.Code, fields
	}
	if status, _ := makeRequest(failedMux, usernameA); status != 500 {
		t.Fatalf("audit outage bootstrap status = %d", status)
	}
	mux := sessionTestMux(t, pg, cache, at, auth.SessionConfig{})
	start := make(chan struct{})
	var wg sync.WaitGroup
	var codes [2]int
	var bodies [2]map[string]string
	for i, name := range []string{usernameA, usernameB} {
		wg.Go(func() { <-start; codes[i], bodies[i] = makeRequest(mux, name) })
	}
	close(start)
	wg.Wait()
	if codes != [2]int{201, 403} && codes != [2]int{403, 201} {
		t.Fatalf("bootstrap returned %v", codes)
	}
	for i, code := range codes {
		if code == 403 {
			if bodies[i]["error"] != "REGISTRATION_DISABLED" {
				t.Fatal("wrong closed-bootstrap DTO")
			}
			continue
		}
		if len(bodies[i]) != 5 || bodies[i]["role"] != "admin" || bodies[i]["createdAt"] == "" || bodies[i]["updatedAt"] == "" {
			t.Fatal("wrong public administrator DTO")
		}
		var audited int
		if err := pg.QueryRow(t.Context(), "SELECT count(*) FROM admin_audit_events WHERE action='admin.register' AND outcome='ok' AND actor_id=$1 AND target_id=$1", bodies[i]["id"]).Scan(&audited); err != nil || audited != 1 {
			t.Fatal("bootstrap record and audit did not commit together")
		}
		_ = accountLogin(t, mux, bodies[i]["username"], sessionFixturePassword)
	}
	limited := operatorRequest(mux, "POST", "/api/auth/register", accountPeer, map[string]string{"username": usernameA, "password": sessionFixturePassword}, "", "")
	if sessionBody(t, limited, 429)["error"] != "RATE_LIMITED" || limited.Header().Get("Retry-After") != "300" {
		t.Fatal("missing shared bootstrap request limit")
	}
}

func currentAccountCode(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal("invalid base32 in enrollment")
	}
	in := binary.BigEndian.AppendUint64(nil, uint64(at.Unix()/30))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(in)
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[offset:])&0x7fffffff)%1000000)
}

func TestOperatorTwoFactorEnrollmentAndSingleUse(t *testing.T) {
	pg := testPool(t)
	id, username := seedOperator(t, pg, nil, false)
	cache := miniredis.RunT(t)
	at := accountAt()
	mux := sessionTestMux(t, pg, cache, at, auth.SessionConfig{})
	token := accountLogin(t, mux, username, sessionFixturePassword)
	request := func(method, suffix string, body map[string]string) (int, map[string]any) {
		r := operatorRequest(mux, method, "/api/auth/2fa/"+suffix, accountPeer, body, token, "")
		out := map[string]any{}
		_ = json.Unmarshal(r.Body.Bytes(), &out)
		return r.Code, out
	}
	assertEnabled := func(want bool) {
		t.Helper()
		code, body := request("GET", "status", nil)
		if code != 200 || len(body) != 1 || body["enabled"] != want {
			t.Fatal("wrong TOTP status")
		}
	}
	assertEnabled(false)
	first := operatorRequest(mux, "POST", "/api/auth/2fa/setup", accountPeer, nil, token, "")
	firstSetup := sessionBody(t, first, 200)
	second := operatorRequest(mux, "POST", "/api/auth/2fa/setup", accountPeer, nil, token, "")
	enrollment := sessionBody(t, second, 200)
	if firstSetup["secret"] == enrollment["secret"] || second.Header().Get("Cache-Control") != "no-store" || len(enrollment) != 3 {
		t.Fatal("setup did not rotate the pending credential or prevent caching")
	}
	secret, _ := enrollment["secret"].(string)
	uriText, _ := enrollment["uri"].(string)
	uri, err := url.Parse(uriText)
	if err != nil || uri.Scheme != "otpauth" || uri.Host != "totp" || uri.Path != "/Iceslab:"+username ||
		uri.Query().Get("secret") != secret || uri.Query().Get("period") != "30" || len(secret) != 32 {
		t.Fatal("invalid enrollment URI")
	}
	qr, _ := enrollment["qr"].(string)
	svg, err := base64.StdEncoding.DecodeString(qr)
	var root struct{ XMLName xml.Name }
	if err != nil || xml.Unmarshal(svg, &root) != nil || root.XMLName.Local != "svg" {
		t.Fatal("setup did not return a base64 SVG")
	}
	assertEnabled(false)
	code := currentAccountCode(t, secret, at)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var statuses [2]int
	for i := range statuses {
		wg.Go(func() { <-start; statuses[i], _ = request("POST", "enable", map[string]string{"code": code}) })
	}
	close(start)
	wg.Wait()
	if statuses[0] != 200 && statuses[1] != 200 || statuses[0] == 200 && statuses[1] == 200 {
		t.Fatalf("enable results = %v", statuses)
	}
	assertEnabled(true)
	if status, body := request("POST", "setup", nil); status != 409 || body["error"] != "CONFLICT" {
		t.Fatal("an enabled account allowed enrollment replacement")
	}

	login := operatorRequest(mux, "POST", "/api/auth/login", accountPeer, map[string]string{"username": username, "password": sessionFixturePassword, "totpCode": code}, "", "")
	if sessionBody(t, login, 401)["error"] != "INVALID_TOTP" {
		t.Fatal("enable's time step was reused at login")
	}
	if status, body := request("POST", "disable", map[string]string{"code": code}); status != 400 || body["error"] != "INVALID_TOTP" {
		t.Fatal("enable's time step was reused at disable")
	}
	later := at.Add(30 * time.Second)
	nextCode := currentAccountCode(t, secret, later)
	laterMux := sessionTestMux(t, pg, cache, later, auth.SessionConfig{})
	result := sessionBody(t, operatorRequest(laterMux, "POST", "/api/auth/2fa/disable", accountPeer, map[string]string{"code": nextCode}, token, ""), 200)
	if len(result) != 2 || result["ok"] != true || result["enabled"] != false {
		t.Fatal("invalid disable DTO")
	}
	if status, body := request("POST", "disable", map[string]string{"code": nextCode}); status != 409 || body["error"] != "NOT_SETUP" {
		t.Fatal("disabled enrollment was spent a second time")
	}
	var enabledCount, disabledCount int
	if err := pg.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE action='admin.2fa.enable'),
		count(*) FILTER (WHERE action='admin.2fa.disable') FROM admin_audit_events WHERE target_id=$1 AND outcome='ok'`, id).Scan(&enabledCount, &disabledCount); err != nil || enabledCount != 1 || disabledCount != 1 {
		t.Fatal("two-factor transitions did not produce exactly one success audit each")
	}
}

func TestOperatorPasswordRevokesSessionsAndRollsBackOnAuditFailure(t *testing.T) {
	pg := testPool(t)
	id, username := seedOperator(t, pg, nil, false)
	cache := miniredis.RunT(t)
	at := accountAt()
	mux := sessionTestMux(t, pg, cache, at, auth.SessionConfig{})
	token := accountLogin(t, mux, username, sessionFixturePassword)
	legacy := sign(t, hs256(), map[string]any{"sub": id.String(), "role": "admin", "jti": uuid.NewString(), "iat": at.Unix(), "exp": at.Add(36 * time.Hour).Unix()}, strings.Repeat("synthetic-key", 3))
	sessionBody(t, operatorRequest(mux, "GET", "/api/auth/me", accountPeer, nil, legacy, ""), 200)
	change := func(mux *http.ServeMux, current, next string) (int, *http.Cookie) {
		r := operatorRequest(mux, "PUT", "/api/auth/password", accountPeer, map[string]string{"currentPassword": current, "newPassword": next}, token, "")
		for _, cookie := range r.Result().Cookies() {
			if cookie.Name == "iceslab_auth" {
				return r.Code, cookie
			}
		}
		return r.Code, nil
	}
	if status, _ := change(mux, "wrong password", newAccountPassword); status != 403 {
		t.Fatal("wrong current password accepted")
	}
	if status, _ := change(mux, sessionFixturePassword, sessionFixturePassword); status != 400 {
		t.Fatal("unchanged password accepted")
	}
	fail := sessionTestMux(t, pg, cache, at, auth.SessionConfig{
		RecordAccountChange: func(context.Context, auth.AccountAuditDB, auth.AccountAudit) error {
			return errors.New("unavailable fixture audit")
		},
	})
	if status, cookie := change(fail, sessionFixturePassword, newAccountPassword); status != 500 || cookie != nil {
		t.Fatal("password change with failed audit appeared successful")
	}
	marker := "auth:sessions-ended:" + id.String()
	if cache.Exists(marker) {
		t.Fatal("failed audit revoked sessions")
	}
	var hash string
	if err := pg.QueryRow(t.Context(), "SELECT password_hash FROM admin_users WHERE id=$1", id).Scan(&hash); err != nil ||
		bcrypt.CompareHashAndPassword([]byte(hash), []byte(sessionFixturePassword)) != nil {
		t.Fatal("password committed after failed audit")
	}
	redisFailure := sessionTestMux(t, pg, cache, at, auth.SessionConfig{
		RecordAccountChange: func(ctx context.Context, db auth.AccountAuditDB, event auth.AccountAudit) error {
			writer := journal.NewWriter(db, nil, kernel.FixedClock(at), nil)
			self := journal.Party{Kind: "admin", ID: &event.AdminID, Label: event.AdminLabel}
			if err := writer.Record(ctx, journal.Entry{Action: event.Action, Actor: self, Target: self, Outcome: event.Outcome}); err != nil {
				return err
			}
			cache.SetError("ERR synthetic revocation unavailable")
			return nil
		},
	})
	status, cookie := change(redisFailure, sessionFixturePassword, newAccountPassword)
	cache.SetError("")
	if status != 500 || cookie != nil || cache.Exists(marker) {
		t.Fatal("password change with failed revocation appeared successful")
	}
	var successes int
	if err := pg.QueryRow(t.Context(), "SELECT count(*) FROM admin_audit_events WHERE target_id=$1 AND action='admin.password.change' AND outcome='ok'", id).Scan(&successes); err != nil || successes != 0 {
		t.Fatal("password success audit survived revocation failure")
	}

	if status, cookie := change(mux, sessionFixturePassword, newAccountPassword); status != 204 || cookie == nil || cookie.MaxAge >= 0 || !cookie.Secure || !cookie.HttpOnly {
		t.Fatal("successful password change did not clear the secure cookie")
	}
	for _, old := range []string{token, legacy} {
		sessionBody(t, operatorRequest(mux, "GET", "/api/auth/me", accountPeer, nil, old, ""), 401)
	}
	fresh := sessionTestMux(t, pg, cache, at.Add(time.Second), auth.SessionConfig{})
	_ = accountLogin(t, fresh, username, newAccountPassword)
	var audited int
	if err := pg.QueryRow(t.Context(), "SELECT count(*) FROM admin_audit_events WHERE target_id=$1 AND action='admin.password.change' AND outcome='ok'", id).Scan(&audited); err != nil || audited != 1 {
		t.Fatal("password mutation did not produce exactly one success audit")
	}
}

func TestOperatorPasswordRequiresUnspentSecondFactor(t *testing.T) {
	pg := testPool(t)
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	id, name := seedOperator(t, pg, &secret, true)
	cache := miniredis.RunT(t)
	at := accountAt()
	mux := sessionTestMux(t, pg, cache, at, auth.SessionConfig{})
	login := operatorRequest(mux, "POST", "/api/auth/login", accountPeer, map[string]string{
		"username": name, "password": sessionFixturePassword, "totpCode": currentAccountCode(t, secret, at),
	}, "", "")
	token, ok := sessionBody(t, login, 200)["token"].(string)
	if !ok {
		t.Fatal("missing fixture token")
	}
	input := map[string]string{"currentPassword": sessionFixturePassword, "newPassword": newAccountPassword}
	request := func(mux *http.ServeMux) *httptest.ResponseRecorder {
		return operatorRequest(mux, "PUT", "/api/auth/password", accountPeer, input, token, "")
	}
	if got := sessionBody(t, request(mux), 403); got["error"] != "TOTP_REQUIRED" || got["requires2fa"] != true {
		t.Fatal("password change did not require the enabled second factor")
	}
	input["totpCode"] = currentAccountCode(t, secret, at)
	if got := sessionBody(t, request(mux), 403); got["error"] != "INVALID_TOTP" {
		t.Fatal("password change reused the login code")
	}
	later := at.Add(30 * time.Second)
	fresh := sessionTestMux(t, pg, cache, later, auth.SessionConfig{})
	input["totpCode"] = currentAccountCode(t, secret, later)
	start := make(chan struct{})
	var results [2]int
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { <-start; results[i] = request(fresh).Code })
	}
	close(start)
	wg.Wait()
	if results[0] > results[1] {
		results[0], results[1] = results[1], results[0]
	}
	if results[0] != 204 || (results[1] != 401 && results[1] != 403) {
		t.Fatalf("concurrent protected password changes returned %v", results)
	}
	var step int64
	var auditCount int
	if err := pg.QueryRow(t.Context(), "SELECT totp_last_used_step, (SELECT count(*) FROM admin_audit_events WHERE action='admin.password.change' AND outcome='ok' AND target_id=$1) FROM admin_users WHERE id=$1", id).Scan(&step, &auditCount); err != nil || step != later.Unix()/30 || auditCount != 1 {
		t.Fatal("password mutation did not atomically spend the second factor once")
	}
}
