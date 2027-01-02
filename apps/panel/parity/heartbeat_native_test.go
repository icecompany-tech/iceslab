package parity_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// assertNativeHeartbeat exercises the real API-stand route. The caller owns
// the loopback server/client; this helper owns only its synthetic node/jobs.
func assertNativeHeartbeat(t *testing.T, db *pgxpool.Pool, public *http.Client, origin string, cache *miniredis.Miniredis) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	id := uuid.New()
	secret := []byte("native-heartbeat-fixture-secret")
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,desired_revision,applied_revision,updated_at)
VALUES($1,$2,'127.0.0.1','online',$3,0,0,now())`, id, "native-heartbeat-"+id.String()[:8], secret); err != nil {
		t.Fatal("insert native heartbeat fixture")
	}
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := db.Exec(cleanupCtx, `DELETE FROM panel.river_job WHERE args->>'nodeId'=$1`, id.String()); err != nil {
			t.Error("cleanup heartbeat jobs")
		}
		if _, err := db.Exec(cleanupCtx, `DELETE FROM nodes WHERE id=$1`, id); err != nil {
			t.Error("cleanup heartbeat node")
		}
	}()

	token := func(key []byte) string {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(id.String()))
		return id.String() + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	request := func(bearer, start string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/internal/nodes/me/status", nil)
		if err != nil {
			t.Fatal("prepare heartbeat request")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if start != "" {
			req.Header.Set("X-Agent-Start-Time", start)
		}
		res, err := public.Do(req)
		if err != nil {
			t.Fatal("send heartbeat request")
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal("read heartbeat response")
		}
		return res.StatusCode, res.Header, string(body)
	}
	if status, _, _ := request("", ""); status != http.StatusUnauthorized {
		t.Fatalf("missing heartbeat bearer returned HTTP %d", status)
	}
	if status, _, body := request(token([]byte("wrong-secret")), "unauthorized"); status != http.StatusUnauthorized || strings.Contains(body, id.String()) {
		t.Fatalf("invalid heartbeat bearer returned HTTP %d or reflected identity", status)
	}
	valid := token(secret)
	if status, headers, body := request(valid, ""); status != http.StatusOK || !strings.Contains(body, `"status":"active"`) {
		t.Fatalf("active heartbeat returned HTTP %d", status)
	} else if headers.Get("X-RateLimit-Limit") != "120" {
		t.Fatalf("heartbeat rate-limit header=%q, want 120", headers.Get("X-RateLimit-Limit"))
	}
	if _, err := db.Exec(ctx, `UPDATE nodes SET status='disabled' WHERE id=$1`, id); err != nil {
		t.Fatal("disable native heartbeat fixture")
	}
	if status, _, body := request(valid, ""); status != http.StatusOK || !strings.Contains(body, `"status":"disabled"`) {
		t.Fatalf("disabled heartbeat returned HTTP %d", status)
	}
	if _, err := db.Exec(ctx, `UPDATE nodes SET status='online',deleted_at=now() WHERE id=$1`, id); err != nil {
		t.Fatal("tombstone native heartbeat fixture")
	}
	if status, _, body := request(valid, ""); status != http.StatusGone || !strings.Contains(body, `"error":"GONE"`) || strings.Contains(body, id.String()) {
		t.Fatalf("tombstoned heartbeat returned HTTP %d", status)
	}
	if status, _, body := request(token([]byte("wrong-secret")), "unauthorized"); status != http.StatusUnauthorized || strings.Contains(body, id.String()) {
		t.Fatalf("invalid tombstone heartbeat returned HTTP %d", status)
	}
	if _, err := db.Exec(ctx, `UPDATE nodes SET deleted_at=NULL,status='online' WHERE id=$1`, id); err != nil {
		t.Fatal("restore native heartbeat fixture")
	}
	if cache == nil {
		t.Fatal("heartbeat fixture requires Redis")
	}

	if status, _, _ := request(valid, "boot-a"); status != http.StatusOK {
		t.Fatal("first start marker heartbeat failed")
	}
	var desired, jobs int
	read := func() {
		t.Helper()
		if err := db.QueryRow(ctx, `SELECT desired_revision,(SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1) FROM nodes WHERE id::text=$1`, id.String()).Scan(&desired, &jobs); err != nil {
			t.Fatal("read heartbeat revision")
		}
	}
	read()
	if desired != 0 || jobs != 0 {
		t.Fatalf("first heartbeat changed revision/jobs: %d/%d", desired, jobs)
	}
	if status, _, _ := request(valid, "boot-a"); status != http.StatusOK {
		t.Fatal("repeated start marker heartbeat failed")
	}
	read()
	if desired != 0 || jobs != 0 {
		t.Fatalf("repeated heartbeat duplicated revision/jobs: %d/%d", desired, jobs)
	}
	if status, _, _ := request(valid, "boot-b"); status != http.StatusOK {
		t.Fatal("changed start marker heartbeat failed")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		read()
		if desired == 1 && jobs == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("changed heartbeat did not enqueue one apply: %d/%d", desired, jobs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if status, _, _ := request(valid, "boot-b"); status != http.StatusOK {
		t.Fatal("repeated changed marker heartbeat failed")
	}
	read()
	if desired != 1 || jobs != 1 {
		t.Fatalf("repeated changed heartbeat duplicated revision/jobs: %d/%d", desired, jobs)
	}
}
