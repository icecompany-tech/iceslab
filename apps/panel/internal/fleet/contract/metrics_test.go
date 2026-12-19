package contract

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const hostMetricsJSON = `{"cpu":{"usagePercent":0,"loadAvg1":0,"loadAvg5":0,"loadAvg15":0,"cores":4,"debug":"private-marker"},"memory":{"totalBytes":9007199254740993,"availableBytes":0,"usedBytes":0,"usedPercent":0},"disk":{"path":"","totalBytes":0,"usedBytes":0,"usedPercent":0},"uptimeSeconds":0,"collectedAt":"2026-12-10T00:00:00.123456789Z","other":"private-marker"}`

func servedMetrics(t *testing.T) (*UserTransport, uuid.UUID) {
	t.Helper()
	p := newTransportTestPKI(t)
	addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/metrics" || r.ContentLength != 0 {
			t.Error("unexpected metrics request")
		}
		_, _ = io.WriteString(w, hostMetricsJSON)
	})
	tr, db := p.transport(t, addr)
	return tr, db.id
}

func TestMetricsPollAndCache(t *testing.T) {
	ctx := t.Context()
	tr, id := servedMetrics(t)
	m, e := tr.PollMetrics(ctx, id)
	if e != nil || m.Memory.TotalBytes != 9007199254740993 || m.CPU.Cores != 4 || m.Disk.Path != "" {
		t.Fatalf("incomplete sample: %v", e)
	}
	mr := miniredis.RunT(t)
	cl := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer cl.Close()
	if e = CacheNodeMetrics(ctx, cl, id, m); e != nil {
		t.Fatal(e)
	}
	key := "node:metrics:" + id.String()
	v, e := cl.MGet(ctx, key).Result()
	if e != nil || len(v) != 1 {
		t.Fatal("dashboard MGET failed", e)
	}
	raw, ok := v[0].(string)
	var round HostMetrics
	if !ok || strings.Contains(raw, "private-marker") || json.Unmarshal([]byte(raw), &round) != nil || round != m {
		t.Fatal("dashboard projection changed or exposed unknown fields")
	}
	if mr.TTL(key) != time.Minute {
		t.Fatal("wrong Redis TTL")
	}
	mr.FastForward(59 * time.Second)
	if !mr.Exists(key) {
		t.Fatal("expired early")
	}
	invalid := m
	invalid.CollectedAt = "invalid"
	if CacheNodeMetrics(ctx, cl, id, invalid) == nil || mr.TTL(key) != time.Second {
		t.Fatal("invalid sample refreshed cache")
	}
	if err := cl.Close(); err != nil {
		t.Fatal(err)
	}
	if CacheNodeMetrics(ctx, cl, id, m) == nil || mr.TTL(key) != time.Second {
		t.Fatal("lost Redis error")
	}
	mr.FastForward(time.Second)
	if mr.Exists(key) {
		t.Fatal("stale after one minute")
	}
}

func TestMetricsPollFailures(t *testing.T) {
	p := newTransportTestPKI(t)
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"503", 503, "private-marker"}, {"redirect", 307, hostMetricsJSON}, {"missing", 200, `{"cpu":{}}`},
		{"null", 200, strings.Replace(hostMetricsJSON, `"cores":4`, `"cores":null`, 1)},
		{"oversized", 200, strings.Repeat(" ", 65537)}, {"duplicate", 200, strings.Replace(hostMetricsJSON, `"cores":4`, `"cores":4,"cores":1`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			tr, db := p.transport(t, addr)
			if _, e := tr.PollMetrics(t.Context(), db.id); e == nil || strings.Contains(e.Error(), "private-marker") {
				t.Fatal("invalid response accepted or leaked")
			}
		})
	}
	slow := p.serve(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	tr, db := p.transport(t, slow)
	start := time.Now()
	if _, e := tr.PollMetrics(t.Context(), db.id); !errors.Is(e, context.DeadlineExceeded) || time.Since(start) < 2800*time.Millisecond || time.Since(start) > 8*time.Second {
		t.Fatalf("three second timeout: %v", e)
	}
	pin := p
	pin.panel = transportCert(t, &p.ca, x509.ExtKeyUsageClientAuth)
	tr, db = pin.transport(t, slow)
	if _, e := tr.PollMetrics(t.Context(), db.id); e == nil || errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("failed to reject unpinned client")
	}
}

func TestMetricsAndHealthTargets(t *testing.T) {
	ctx := t.Context()
	db := coreGateConn(t)
	if _, e := db.Exec(ctx, "CREATE TEMP TABLE nodes (LIKE public.nodes INCLUDING ALL)"); e != nil {
		t.Fatal(e)
	}
	store := NewNodes(db)
	allowedMetrics := map[uuid.UUID]bool{}
	allowedHealth := map[uuid.UUID]bool{}
	for i, status := range []string{"unknown", "online", "degraded", "unreachable", "disabled", "online"} {
		id := uuid.New()
		deleted := i == 5
		_, e := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at,deleted_at) VALUES($1,$2,$2,$3,decode('00','hex'),now(),CASE WHEN $4 THEN now() END)`, id, id.String(), status, deleted)
		if e != nil {
			t.Fatal(e)
		}
		n, found, e := store.PollNode(ctx, id)
		if e != nil || found != (status != "disabled" && !deleted) {
			t.Fatalf("per-node eligibility: %s %v", status, e)
		}
		if found {
			if n.version == "" || n.ID != id || n.Status != status {
				t.Fatal("invalid per-node row")
			}
			allowedHealth[id] = true
		}
		if found && status != "unreachable" {
			allowedMetrics[id] = true
		}
	}
	if _, ok, e := store.PollNode(ctx, uuid.New()); e != nil || ok {
		t.Fatal("unknown target", e)
	}
	rows, e := store.PollNodes(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, r := range rows {
		n, ok, e := store.PollNode(ctx, r.ID)
		if e != nil || !ok || !reflect.DeepEqual(n, r) {
			t.Fatal("single and full poll differ", e)
		}
	}
	ids, e := store.PollNodeIDs(ctx)
	if e != nil || len(ids) != len(allowedHealth) {
		t.Fatal("health-only IDs", e)
	}
	for _, id := range ids {
		if !allowedHealth[id] {
			t.Fatal("ineligible health target")
		}
	}
	metrics, e := store.MetricsTargets(ctx)
	if e != nil || len(metrics) != len(allowedMetrics) {
		t.Fatal("metrics IDs", e)
	}
	for _, m := range metrics {
		if !allowedMetrics[m.ID] || m.Address != m.ID.String() {
			t.Fatal("ineligible metrics target")
		}
	}
	if _, e = db.Exec(ctx, "DELETE FROM nodes WHERE id=$1", ids[0]); e != nil {
		t.Fatal(e)
	}
	if _, ok, e := store.PollNode(ctx, ids[0]); e != nil || ok {
		t.Fatal("deleted target selected", e)
	}
	remaining, e := store.PollNodeIDs(ctx)
	if e != nil || slices.Contains(remaining, ids[0]) {
		t.Fatal("deleted target scheduled", e)
	}
}

func TestMetricsCacheRealRedis(t *testing.T) {
	url := os.Getenv("FLEET_METRICS_TEST_REDIS_URL")
	if url == "" {
		t.Skip("requires isolated Redis")
	}
	opt, e := redis.ParseURL(url)
	if e != nil {
		t.Fatal("invalid test Redis endpoint")
	}
	cl := redis.NewClient(opt)
	defer cl.Close()
	tr, id := servedMetrics(t)
	ctx := t.Context()
	m, e := tr.PollMetrics(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	if e = CacheNodeMetrics(ctx, cl, id, m); e != nil {
		t.Fatal(e)
	}
	key := "node:metrics:" + id.String()
	ttl, e := cl.PTTL(ctx, key).Result()
	if e != nil || ttl > time.Minute || ttl < 58*time.Second {
		t.Fatal("Redis PTTL", ttl, e)
	}
	raw, e := cl.Get(ctx, key).Result()
	if e != nil || strings.Contains(raw, "private-marker") {
		t.Fatal("Redis sample invalid")
	}
	deadline := time.Now().Add(65 * time.Second)
	for time.Now().Before(deadline) {
		n, e := cl.Exists(ctx, key).Result()
		if e != nil {
			t.Fatal(e)
		}
		if n == 0 {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("Redis retained the sample after TTL")
}
