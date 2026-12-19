package audit_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/journal/audit"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

func TestAuditHTTPAndSignInLimits(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PANEL_TEST_DATABASE_URL is not set")
		}
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	m := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	defer redisClient.Close()
	tick := time.Date(2073, 1, 4, 13, 9, 8, 123456789, time.UTC)
	writer := contract.NewWriter(tx, redisClient, kernel.FixedClock(tick), nil)
	actorID := uuid.New()
	admin := contract.Party{ID: &actorID, Kind: "admin", Label: "inventory-" + actorID.String()[:8]}
	if _, err := tx.Exec(ctx, "INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'dummy',now())", actorID, admin.Label); err != nil {
		t.Fatal(err)
	}
	last, err := writer.LastSuccessfulLogin(ctx, actorID)
	if err != nil || last != nil {
		t.Fatal("unexpected previous login")
	}
	auth := contract.Login{AdminID: &actorID, AdminLabel: admin.Label, PeerIP: netip.MustParseAddr("::ffff:192.0.2.61"), TwoFactor: true}
	if err := writer.RecordLogin(ctx, auth); err != nil {
		t.Fatal(err)
	}
	last, err = writer.LastSuccessfulLogin(ctx, actorID)
	if err != nil || last == nil || !last.Equal(tick.Truncate(time.Millisecond)) {
		t.Fatal("last login precision")
	}
	login := contract.Login{PeerIP: netip.MustParseAddr("::1"), AdminLabel: "untrusted text", Refusal: "INVALID_CREDENTIALS"}
	for range 22 {
		if err := writer.RecordLogin(ctx, login); err != nil {
			t.Fatal(err)
		}
	}
	login.Locked = true
	if err := writer.RecordLogin(ctx, login); err != nil {
		t.Fatal(err)
	}
	login.Locked = false
	login.Refusal = "TOTP_REQUIRED"
	if err := writer.RecordLogin(ctx, login); err != nil {
		t.Fatal(err)
	}
	login.Refusal = "ACCOUNT_LOCKED"
	if err := writer.RecordLogin(ctx, login); err != nil {
		t.Fatal(err)
	}
	prefix := "audit:login-refused:" + strconv.FormatInt(tick.Truncate(time.Hour).UnixMilli(), 10) + ":"
	if value, _ := m.Get(prefix + "all"); value != "20" || m.TTL(prefix+"all") != 3660*time.Second {
		t.Fatal("shared counter or expiry changed")
	}
	m.Set(prefix+"all", "300")
	if err := writer.RecordLogin(ctx, contract.Login{PeerIP: netip.MustParseAddr("192.0.2.20"), Refusal: "INVALID_TOTP", TwoFactor: true}); err != nil {
		t.Fatal(err)
	}
	if value, _ := m.Get(prefix + "all"); value != "301" {
		t.Fatal("global counter was not incremented")
	}
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("audit-test", "1"))
	audit.Register(api, audit.NewStore(tx))
	type record struct {
		ID            string
		Actor, Target contract.Party
		Refusal       *string
		Detail        map[string]any
		SourceNetwork *string
	}
	type response struct {
		Events     []record
		NextCursor *string
		Error      string
	}
	get := func(q string, want int) response {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/audit?"+q, nil))
		if w.Code != want {
			t.Fatalf("want %d, got %d", want, w.Code)
		}
		var res response
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	loginQuery := "action=auth.login&from=2073-01-04T13:09:08.123Z&to=2073-01-04T13:09:08.124Z"
	got := get(loginQuery, 200).Events
	if len(got) != 24 {
		t.Fatalf("got %d login records", len(got))
	}
	if got[0].Target.Label != "all" || got[0].SourceNetwork != nil || got[0].Detail["suppressed"] != float64(1) {
		t.Fatal("global summary")
	}
	if got[1].Target.Label != "unknown account" || got[1].Detail["locked"] != true || got[1].Refusal == nil || *got[1].Refusal != "INVALID_CREDENTIALS" {
		t.Fatal("lock-triggering attempt")
	}
	if got[2].SourceNetwork == nil || *got[2].SourceNetwork != "0:0:0::/48" || got[2].Detail["suppressed"] != float64(2) {
		t.Fatal("network summary")
	}
	if *got[len(got)-1].SourceNetwork != "192.0.2.0/24" {
		t.Fatal("address mask")
	}
	secondPage := get(loginQuery+"&limit=2", 200)
	if secondPage.NextCursor == nil {
		t.Fatal("missing cursor")
	}
	if records := get(loginQuery+"&limit=2&cursor="+url.QueryEscape(*secondPage.NextCursor), 200).Events; len(records) != 2 || records[0].ID != got[2].ID {
		t.Fatal("keyset did not cross a timestamp tie")
	}
	if r := get("cursor=broken", 400); r.Error != "BAD_CURSOR" {
		t.Fatal("expected BAD_CURSOR")
	}
	if r := get("limit=201&from=bad", 400); r.Error != "VALIDATION_ERROR" {
		t.Fatal("expected schema issues")
	}
	subject := uuid.New()
	save := func(action string, target contract.Party, raw string) {
		t.Helper()
		if e := writer.Record(ctx, contract.Entry{Actor: admin, Action: action, Target: target, Outcome: "ok", Detail: json.RawMessage(raw)}); e != nil {
			t.Fatal(e)
		}
	}
	save("users.bulk", contract.Party{Kind: "user", Label: "bulk"}, `{"action":"reset-traffic","requested":1,"succeeded":1,"failed":0,"userIds":["`+subject.String()+`"]}`)
	save("user.delete", contract.Party{Kind: "user", ID: &subject, Label: "fi***"}, `{"password":"never persist"}`)
	save("settings.update", contract.Party{Kind: "settings", Label: `qa\literal`}, `{"changed":["feature"]}`)
	save("settings.update", contract.Party{Kind: "settings", Label: "qa%literal"}, `{}`)
	if r := get("targetId="+subject.String()+"&targetKind=user&actorId="+actorID.String(), 200); len(r.Events) != 2 || r.Events[0].Detail != nil || r.Events[1].Detail["succeeded"] != float64(1) {
		t.Fatal("target bulk containment or closed detail schema")
	}
	if r := get("action=settings.&actorId="+actorID.String()+"&search="+url.QueryEscape("qa%literal"), 200); len(r.Events) != 1 || r.Events[0].Target.Label != `qa\literal` {
		t.Fatal("escaped search parity")
	}
	if _, e := tx.Exec(ctx, `DELETE FROM admin_audit_events WHERE actor_id=$1`, actorID); e != nil {
		t.Fatal(e)
	}
	if last, e := writer.LastSuccessfulLogin(ctx, actorID); e != nil || last != nil {
		t.Fatal("no retained sign-in")
	}
	m.Close()
	login.Refusal = "INVALID_CREDENTIALS"
	login.PeerIP = netip.MustParseAddr("192.0.2.18")
	if err := writer.RecordLogin(ctx, login); err != nil {
		t.Fatal(err)
	}
	if r := get(loginQuery, 200); len(r.Events) != 24 || strings.Contains(r.Events[0].Target.Label, "untrusted") {
		t.Fatal("counter failure lost refusal or retained unknown login name")
	}
	if err := writer.RecordLogin(ctx, auth); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	committed := contract.NewWriter(pool, redisClient, kernel.FixedClock(tick), nil)
	if last, err := committed.LastSuccessfulLogin(ctx, actorID); err != nil || last != nil {
		t.Fatal("rolled-back login remained visible")
	}
}
