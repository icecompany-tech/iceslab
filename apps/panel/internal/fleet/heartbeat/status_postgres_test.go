package heartbeat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestHeartbeatStatusPostgres(t *testing.T) {
	dsn := os.Getenv("ICESLAB_HEARTBEAT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated ICESLAB_HEARTBEAT_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_heartbeat_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected dedicated iceslab_heartbeat_test database on IPv4 loopback")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open heartbeat fixture")
	}
	t.Cleanup(db.Close)

	id := uuid.New()
	secret := []byte("synthetic-heartbeat-secret")
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
VALUES($1,$2,'127.0.0.1','online',$3,now())`, id, "heartbeat-"+id.String()[:8], secret); err != nil {
		t.Fatal("insert heartbeat fixture")
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := db.Exec(cleanupCtx, `DELETE FROM nodes WHERE id=$1`, id); err != nil {
			t.Errorf("cleanup heartbeat fixture: %v", err)
		}
	})

	sign := func(raw string, key []byte) string {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(raw))
		return raw + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	token := sign(id.String(), secret)
	store := New(db)
	check := func(wantID uuid.UUID, wantStatus string, token string) {
		t.Helper()
		gotID, gotStatus, err := store.HeartbeatStatus(ctx, token)
		if err != nil || gotID != wantID || gotStatus != wantStatus {
			t.Fatalf("heartbeat status id=%s status=%q err=%v, want id=%s status=%q", gotID, gotStatus, err, wantID, wantStatus)
		}
	}
	check(id, "active", token)

	if _, err := db.Exec(ctx, `UPDATE nodes SET status='disabled' WHERE id=$1`, id); err != nil {
		t.Fatal("disable heartbeat fixture")
	}
	check(id, "disabled", token)

	if _, err := db.Exec(ctx, `UPDATE nodes SET status='online',deleted_at=now() WHERE id=$1`, id); err != nil {
		t.Fatal("tombstone heartbeat fixture")
	}
	check(id, "gone", token)

	badID, badStatus, badErr := store.HeartbeatStatus(ctx, sign(id.String(), []byte("wrong-fixture-key")))
	if badErr != nil || badID != uuid.Nil || badStatus != "invalid" {
		t.Fatalf("bad signature leaked status: id=%s status=%q err=%v", badID, badStatus, badErr)
	}
	if _, _, err := store.HeartbeatStatus(ctx, id.String()+"."+strings.Repeat("!", 43)); err != nil {
		t.Fatal("malformed signature caused a database error")
	}
}
