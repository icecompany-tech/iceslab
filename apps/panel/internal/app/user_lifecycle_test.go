package app

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

func TestUserLifecycleWrites(t *testing.T) {
	dsn := os.Getenv("USER_LIFECYCLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires dedicated migrated USER_LIFECYCLE_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || !strings.HasSuffix(u.Path, "_test") {
		t.Fatal("expected a dedicated loopback test database")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open lifecycle fixture")
	}
	t.Cleanup(pool.Close)
	r := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: r.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	parts := Parts{Redis: redisClient, Client: clientip.New(0), Gates: gate.NewStore(redisClient), Logger: logger, Version: "test",
		Auth: auth.NewVerifier([]byte(strings.Repeat("a", 32)), auth.NewDBStore(pool, redisClient), kernel.SystemClock{}, func(string, error) {}),
	}
	writer, err := newUserManagementWriter(pool, settings.Notifications{WebhookURLs: []string{"http://127.0.0.1:1/test"}, WebhookSecret: uuid.NewString()}, logger)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := newAPIStandHandler(parts, pool, nil, writer, settings.APIStand{PublicOrigin: "https://stand.test"})
	if err != nil {
		t.Fatal(err)
	}
	prefix := "lif" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	secret := "icp_" + uuid.NewString()
	sum := sha256.Sum256([]byte(secret))
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO api_tokens(id,name,token_hash,scopes) VALUES($1,$2,$3,'[\"users:write\",\"users:read\"]')", uuid.New(), prefix, hex.EncodeToString(sum[:]))
	t.Cleanup(func() {
		c := context.Background()
		for _, q := range []string{
			"DELETE FROM panel.river_job WHERE args->>'userId' IN (SELECT id::text FROM users WHERE left(username,length($1))=$1)",
			"DELETE FROM admin_audit_events WHERE actor_label='api token: ' || $1",
			"DELETE FROM users WHERE left(username,length($1))=$1",
			"DELETE FROM api_tokens WHERE name=$1",
		} {
			if _, e := pool.Exec(c, q, prefix); e != nil {
				t.Error("clean lifecycle fixture", e)
			}
		}
	})
	type response struct {
		code int
		body []byte
	}
	call := func(method, path string, body any) response {
		data, _ := json.Marshal(body)
		request := httptest.NewRequestWithContext(ctx, method, path, nil)
		if body != nil {
			request = httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(string(data)))
			request.Header.Set("Content-Type", "application/json")
		}
		request.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, request)
		return response{rec.Code, rec.Body.Bytes()}
	}
	want := func(resp response, code int, fail string) {
		t.Helper()
		var parsed struct{ Error string }
		if fail != "" {
			_ = json.Unmarshal(resp.body, &parsed)
		}
		if resp.code != code || parsed.Error != fail {
			t.Fatalf("HTTP %d/%s, want %d/%s", resp.code, parsed.Error, code, fail)
		}
	}
	name := prefix + "-import"
	token := uuid.NewString()
	vless := uuid.NewString()
	source := uuid.NewString()
	created := "2025-02-02T10:00:00.000Z"
	expiry := "2040-03-02T12:00:00.000Z"
	post := func(fields map[string]any) response { return call("POST", "/api/users", fields) }
	refreshes := 0
	writer.OnAccessCommitted = func() {
		refreshes++
		var visible bool
		if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE username=$1)", name).Scan(&visible); err != nil || !visible {
			t.Error("subscription refresh before user commit")
		}
	}
	accepted := post(map[string]any{"username": name, "sourceId": source, "subscriptionToken": token, "vlessUuid": vless,
		"createdAt": created, "expireAt": expiry, "expireDays": 1, "trafficLimitGb": 3, "enabledProtocols": []string{}})
	want(accepted, 201, "")
	var account users.User
	if e := json.Unmarshal(accepted.body, &account); e != nil || account.ID == uuid.Nil || account.CreatedAt != created || account.ExpireAt == nil || *account.ExpireAt != expiry || account.SubscriptionToken != token || len(account.GroupIDs) != 1 || len(account.EnabledProtocols) != 0 {
		t.Fatal("import/default squad projection")
	}
	want(post(map[string]any{"username": name, "subscriptionToken": token}), 409, "USERNAME_TAKEN")
	want(post(map[string]any{"username": prefix + "-taken", "subscriptionToken": token}), 409, "SUBSCRIPTION_TOKEN_TAKEN")
	want(post(map[string]any{"username": prefix + "-source", "sourceId": source}), 409, "SOURCE_ID_TAKEN")
	erased := uuid.NewString()
	hash := sha256.Sum256([]byte(erased))
	digest := hex.EncodeToString(hash[:])
	exec("INSERT INTO erased_user_sources(source_id_sha256) VALUES($1)", digest)
	t.Cleanup(func() {
		_, e := pool.Exec(context.Background(), "DELETE FROM erased_user_sources WHERE source_id_sha256=$1", digest)
		if e != nil {
			t.Error(e)
		}
	})
	want(post(map[string]any{"username": prefix + "-erased", "sourceId": erased}), 409, "SOURCE_ID_ERASED")
	want(post(map[string]any{"username": prefix + "-absent", "groupIds": []uuid.UUID{uuid.New()}}), 409, "REFERENCED")
	want(post(map[string]any{"username": prefix + "-dupe", "groupIds": []uuid.UUID{account.GroupIDs[0], account.GroupIDs[0]}}), 409, "UNIQUE_CONFLICT")
	if refreshes != 1 {
		t.Fatalf("got %d subscription refreshes for one committed creation", refreshes)
	}
	writer.OnAccessCommitted = nil
	var private, public, xray string
	if e := pool.QueryRow(ctx, "SELECT amneziawg_private_key,amneziawg_public_key,xray_uuid FROM users WHERE id=$1", account.ID).Scan(&private, &public, &xray); e != nil || xray != vless {
		t.Fatal("imported VLESS identity")
	}
	raw, e := base64.StdEncoding.DecodeString(private)
	if e != nil {
		t.Fatal("invalid private key encoding")
	}
	wg, e := ecdh.X25519().NewPrivateKey(raw)
	if e != nil || base64.StdEncoding.EncodeToString(wg.PublicKey().Bytes()) != public {
		t.Fatal("invalid created AWG pair")
	}
	channel := make(chan response, 2)
	for range 2 {
		go func() { channel <- post(map[string]any{"username": prefix + "-raced"}) }()
	}
	one, two := <-channel, <-channel
	if one.code != 201 {
		one, two = two, one
	}
	want(one, 201, "")
	want(two, 409, "USERNAME_TAKEN")
	countJobs := func() int {
		t.Helper()
		var n int
		if e := pool.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE args->>'userId'=$1", account.ID.String()).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	// Only this token's synthetic actor is rejected. The deferred trigger fails
	// at COMMIT after the user, membership job and notification were all written.
	trigger := pgx.Identifier{prefix + "_audit"}.Sanitize()
	function := pgx.Identifier{prefix + "_reject"}.Sanitize()
	exec(fmt.Sprintf("CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture rejection'; END $$", function))
	t.Cleanup(func() {
		if _, e := pool.Exec(context.Background(), "DROP FUNCTION IF EXISTS "+function+"()"); e != nil {
			t.Error(e)
		}
	})
	exec(fmt.Sprintf("CREATE CONSTRAINT TRIGGER %s AFTER INSERT ON admin_audit_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.actor_label='api token: %s') EXECUTE FUNCTION %s()", trigger, prefix, function))
	drop := "DROP TRIGGER IF EXISTS " + trigger + " ON admin_audit_events"
	t.Cleanup(func() {
		if _, e := pool.Exec(context.Background(), drop); e != nil {
			t.Error(e)
		}
	})
	route := "/api/users/" + account.ID.String()
	bulk := func(action string, ids []uuid.UUID, days int) response {
		input := map[string]any{"userIds": ids, "action": action}
		if days > 0 {
			input["expireDays"] = days
		}
		return call("POST", "/api/users/bulk", input)
	}
	ids := []uuid.UUID{account.ID}
	before := countJobs()
	want(call("POST", route+"/reissue-credentials", nil), 500, "INTERNAL_ERROR")
	want(bulk("disable", ids, 0), 500, "INTERNAL_ERROR")
	want(call("DELETE", route, nil), 500, "INTERNAL_ERROR")
	unchanged := call("GET", route, nil)
	want(unchanged, 200, "")
	var still users.User
	if e := json.Unmarshal(unchanged.body, &still); e != nil || still.SubscriptionToken != token || still.Status != "active" || countJobs() != before {
		t.Fatal("failed commit exposed a change")
	}
	exec(drop)
	want(bulk("extend", ids, 0), 400, "VALIDATION_ERROR")
	missing := uuid.New()
	extended := bulk("extend", []uuid.UUID{account.ID, missing, account.ID}, 2)
	want(extended, 200, "")
	var result users.BulkResult
	if e := json.Unmarshal(extended.body, &result); e != nil || result.Requested != 3 || result.Succeeded != 2 || !slices.Equal(result.OK, []uuid.UUID{account.ID, account.ID}) || len(result.Failed) != 1 || result.Failed[0].UserID != missing {
		t.Fatal("mixed bulk results")
	}
	var instant time.Time
	if e := pool.QueryRow(ctx, "SELECT expire_at FROM users WHERE id=$1", account.ID).Scan(&instant); e != nil || instant.Format(time.DateOnly) != "2040-03-06" {
		t.Fatal("extend must accumulate on the current expiry")
	}
	exec("UPDATE user_traffic SET used_traffic_bytes=89,lifetime_traffic_bytes=123 WHERE user_id=$1", account.ID)
	want(bulk("reset-traffic", ids, 0), 200, "")
	var used, life int64
	if e := pool.QueryRow(ctx, "SELECT used_traffic_bytes,lifetime_traffic_bytes FROM user_traffic WHERE user_id=$1", account.ID).Scan(&used, &life); e != nil || used != 0 || life != 123 {
		t.Fatal("bulk traffic reset")
	}
	want(bulk("revoke", ids, 0), 200, "")
	var revoked bool
	if e := pool.QueryRow(ctx, "SELECT sub_revoked_at IS NOT NULL FROM users WHERE id=$1", account.ID).Scan(&revoked); e != nil || !revoked {
		t.Fatal("bulk revoke")
	}
	want(bulk("delete", ids, 0), 200, "")
	want(call("GET", route, nil), 404, "NOT_FOUND")
}
