package geosets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

type geoTestRT struct {
	base   *url.URL
	client *http.Client
}

func (r geoTestRT) RoundTrip(req *http.Request) (*http.Response, error) {
	next := req.Clone(req.Context())
	next.URL.Scheme = r.base.Scheme
	next.URL.Host = r.base.Host
	return r.client.Transport.RoundTrip(next)
}
func TestGeoHTTPWritesAndRiver(t *testing.T) {
	dsn := os.Getenv("PANEL_GEO_WRITE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated migrated PostgreSQL and an idle geo_sets queue")
	}
	ctx := t.Context()
	pool, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("invalid test DSN")
	}
	defer pool.Close()
	if e = schema.UpMemberships(ctx, pool, nil); e != nil {
		t.Fatal(e)
	}
	name := "geo-" + uuid.NewString()[:8]
	key := []byte(`{"version":2,"rules":[{"domain":"example.test"}]}`)
	hash := fmt.Sprintf("%x", sha256.Sum256(key))
	var side, cond atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/data.sha256sum" {
			side.Add(1)
			_, _ = io.WriteString(w, hash+"  data")
			return
		}
		if r.Header.Get("If-None-Match") == "qa-tag" {
			cond.Add(1)
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", "qa-tag")
		_, _ = w.Write(key)
	}))
	defer srv.Close()
	addr, _ := url.Parse(srv.URL)
	cl := &http.Client{Transport: geoTestRT{addr, srv.Client()}, CheckRedirect: geoClient().CheckRedirect}
	fs := &fetchStore{pool: pool, download: func(ctx context.Context, s downloadSpec) fetched { return fetch(ctx, cl, s) }}
	refs := []Reference{}
	flags := RolloutFacts{}
	node := uuid.New()
	pinCount := 0
	pushes := 0
	failSync := false
	h := WriteHooks{Project: func(ctx context.Context, tx Tx, set uuid.UUID) (any, error) {
		var n, s string
		var v *string
		err := tx.QueryRow(ctx, `SELECT s.name,s.status,v.version FROM geo_sets s LEFT JOIN geo_set_versions v ON v.id=s.current_version_id WHERE s.id=$1`, set).Scan(&n, &s, &v)
		return map[string]any{"id": set, "name": n, "status": s, "version": v}, err
	}, References: func(ctx context.Context, tx Tx, name string) ([]Reference, error) { return refs, nil }, Plan: func(context.Context, Tx, uuid.UUID) (RolloutFacts, error) { return flags, nil }, MovePin: func(context.Context, Tx, uuid.UUID, uuid.UUID, uuid.UUID) (bool, error) { pinCount++; return true, nil }, Sync: func(context.Context, Tx, uuid.UUID) error {
		if failSync {
			return errors.New("test refusal")
		}
		pushes++
		return nil
	}, Fetch: func(ctx context.Context, tx Tx, id uuid.UUID) error { return EnqueueFetch(ctx, pool, tx, id) }}
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("geo", "test")
	cfg.CreateHooks = nil
	api := humago.New(mux, cfg)
	g := huma.NewGroup(api)
	g.UseMiddleware(httpjson.ParseBody)
	RegisterWrites(g, api, NewWriter(pool, h))
	request := func(method, path, ct string, b []byte, status int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, "/api/geo-sets"+path, bytes.NewReader(b))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: %d, want %d (%s)", method, path, w.Code, status, w.Body.String())
		}
		v := map[string]any{}
		if w.Body.Len() > 0 {
			if e := json.Unmarshal(w.Body.Bytes(), &v); e != nil {
				t.Fatal(e)
			}
		}
		return v
	}
	form := func(method, path, n string, b []byte) map[string]any {
		t.Helper()
		var body bytes.Buffer
		f := multipart.NewWriter(&body)
		_ = f.WriteField("name", n)
		_ = f.WriteField("kind", "geosite")
		p, _ := f.CreateFormFile("file", "source.dat")
		_, _ = p.Write(b)
		_ = f.Close()
		return request(method, path, f.FormDataContentType(), body.Bytes(), 202)
	}
	j := func(m, p, s string, status int) map[string]any {
		return request(m, p, "application/json", []byte(s), status)
	}
	clean := func(set uuid.UUID) { _, _ = pool.Exec(ctx, `DELETE FROM geo_sets WHERE id=$1`, set) }
	created := form("POST", "/upload", name, key)
	id := uuid.MustParse(created["id"].(string))
	defer clean(id)
	path := "/" + id.String()
	if created["status"] != "verified" || created["version"] != hash[:12] {
		t.Fatal("uploaded JSON was not verified")
	}
	var format string
	var tags []byte
	if e := pool.QueryRow(ctx, `SELECT s.format,v.tags FROM geo_sets s JOIN geo_set_versions v ON v.id=s.current_version_id WHERE s.id=$1`, id).Scan(&format, &tags); e != nil || format != "rule-set-json" || !strings.Contains(string(tags), name) {
		t.Fatal("tags/format did not persist", e)
	}
	if v := form("PUT", path+"/file", name, []byte("invalid")); v["status"] != "broken" || v["version"] != hash[:12] {
		t.Fatal("bad replacement displaced verified content")
	}
	j("POST", path+"/refresh", "{}", 400)
	j("POST", path+"/rollout", `{"version":"stale"}`, 409)
	flags = RolloutFacts{BrokenEntries: []string{"tag"}, Breaks: []int{1}}
	roll := fmt.Sprintf(`{"version":"%s"}`, hash[:12])
	j("POST", path+"/rollout", roll, 409)
	flags = RolloutFacts{Nodes: []FilePlan{{ID: node, Missing: true}}}
	failSync = true
	j("POST", path+"/rollout", roll, 500)
	failSync = false
	if j("POST", path+"/rollout", roll, 202)["nodes"] != float64(1) || pinCount != 2 || pushes != 1 {
		t.Fatal("incorrect rollout")
	}
	refs = []Reference{{Kind: "route-policy", Name: "qa", ID: uuid.New()}}
	j("PATCH", path, fmt.Sprintf(`{"name":"%s-2"}`, name), 409)
	request("DELETE", path, "", nil, 409)
	refs = nil
	j("PATCH", path, fmt.Sprintf(`{"name":"%s-2"}`, name), 200)
	payload := fmt.Sprintf(`{"name":"%s","kind":"geosite","source":{"type":"url","url":"https://fixture.example/data","sha256Source":"sidecar"}}`, name)
	res := j("POST", "", payload, 202)
	u := uuid.MustParse(res["id"].(string))
	defer clean(u)
	if res["status"] != "checking" {
		t.Fatal("URL source not queued")
	}
	j("POST", "", payload, 409)
	workers := river.NewWorkers()
	river.AddWorker(workers, &fetchWorker{service: fs})
	runner, e := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "panel", Workers: workers, Queues: map[string]river.QueueConfig{geoQueue: {MaxWorkers: 1}}})
	if e != nil {
		t.Fatal(e)
	}
	if e = runner.Start(ctx); e != nil {
		t.Fatal(e)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runner.StopAndCancel(stop)
	}()
	wait := func(ok func() bool) {
		t.Helper()
		d := time.Now().Add(14 * time.Second)
		for !ok() {
			if time.Now().After(d) {
				t.Fatal("timed out waiting for worker")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	wait(func() bool {
		var n int
		_ = pool.QueryRow(ctx, "SELECT count(*) FROM geo_sets WHERE id=$1 AND status='verified'", u).Scan(&n)
		return n == 1
	})
	if side.Load() != 1 {
		t.Fatal("sidecar not checked")
	}
	j("POST", "/"+u.String()+"/refresh", "{}", 202)
	wait(func() bool {
		var n int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM panel.river_job WHERE kind='geo_fetch' AND args->>'setId'=$1 AND state='completed'`, u.String()).Scan(&n)
		return cond.Load() == 1 && n >= 2
	})
	request("DELETE", path, "", nil, 204)
	var kept int
	if e = pool.QueryRow(ctx, "SELECT count(*) FROM geo_set_versions WHERE geo_set_id=$1", u).Scan(&kept); e != nil || kept != 1 {
		t.Fatal("unrelated source lost version", e)
	}
	request("DELETE", "/"+u.String(), "", nil, 204)
	request("DELETE", path, "", nil, 404)
}

func TestGeoFetchDoesNotCommitSupersededSource(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("PANEL_GEO_WRITE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	pool, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("invalid test DSN")
	}
	defer pool.Close()
	id := uuid.New()
	name := "geo-" + id.String()[:8]
	_, e = pool.Exec(ctx, `INSERT INTO geo_sets(id,name,kind,source_type,url,sha256_source,status,updated_at) VALUES($1,$2,'geosite','url','https://fixture.example/old','sidecar','checking',now())`, id, name)
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Exec(ctx, "DELETE FROM geo_sets WHERE id=$1", id)
	service := fetchStore{pool: pool, download: func(ctx context.Context, s downloadSpec) fetched {
		if _, e = pool.Exec(ctx, `UPDATE geo_sets SET url='https://fixture.example/new' WHERE id=$1`, id); e != nil {
			t.Fatal(e)
		}
		return fetched{Broken: "old attempt"}
	}}
	if e = service.work(ctx, id, nil); e == nil {
		t.Fatal("old response was not retried")
	}
	var status string
	var reason *string
	if e = pool.QueryRow(ctx, "SELECT status,error FROM geo_sets WHERE id=$1", id).Scan(&status, &reason); e != nil || status != "checking" || reason != nil {
		t.Fatal("stale completion changed current source", e)
	}
}

func TestGeoDownloadTargetAddress(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "::1", "169.254.1.1", "fe80::1", "64:ff9b::7f00:1", "0.0.0.7", "100.64.0.1", "240.0.0.1"} {
		if allowedIP(netip.MustParseAddr(ip)) {
			t.Fatal("non-public route accepted")
		}
	}
}

func TestDueGeoScheduleAndBuiltinPins(t *testing.T) {
	dsn := os.Getenv("PANEL_GEO_WRITE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx := t.Context()
	p, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("invalid test database")
	}
	defer p.Close()
	now := time.Now().UTC().Truncate(time.Second)
	rows := []struct {
		id             uuid.UUID
		source, status string
		checked        *time.Time
		yes            bool
	}{}
	ago := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	for _, x := range []struct {
		source, status string
		at             *time.Time
		due            bool
	}{{"url", "verified", ago(24 * time.Hour), true}, {"url", "verified", ago(24*time.Hour - time.Millisecond), false}, {"url", "broken", ago(time.Hour), true}, {"url", "broken", ago(time.Hour - time.Millisecond), false}, {"url", "checking", nil, true}, {"upload", "verified", nil, false}, {"rule-url", "verified", nil, false}} {
		id := uuid.New()
		ruleName := any(nil)
		if x.source == "rule-url" {
			ruleName = "qa-rule-" + id.String()[:12]
		}
		_, e := p.Exec(ctx, `INSERT INTO geo_sets(id,name,kind,source_type,rule_name,status,refresh_hours,checked_at,updated_at) VALUES($1,$2,'geosite',$3,$6,$4,24,$5,now())`, id, "qa-"+id.String()[:12], x.source, x.status, x.at, ruleName)
		if e != nil {
			t.Fatal(e)
		}
		defer p.Exec(ctx, "DELETE FROM geo_sets WHERE id=$1", id)
		defer p.Exec(ctx, "DELETE FROM panel.river_job WHERE kind='geo_fetch' AND args->>'setId'=$1", id.String())
		rows = append(rows, struct {
			id             uuid.UUID
			source, status string
			checked        *time.Time
			yes            bool
		}{id, x.source, x.status, x.at, x.due})
	}
	for range 2 {
		if _, e = EnqueueDue(ctx, p, now); e != nil {
			t.Fatal(e)
		}
	}
	for _, r := range rows {
		var count int
		if e = p.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='geo_fetch' AND args->>'setId'=$1", r.id.String()).Scan(&count); e != nil || count > 1 || (count == 1) != r.yes {
			t.Fatal("wrong due / dedup", r.status, r.yes, count, e)
		}
	}
	producer, e := geoProducer(p)
	if e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e = builtins(ctx, p, producer); e != nil {
			t.Fatal(e)
		}
	}
	for _, k := range []string{"geosite", "geoip"} {
		var tag string
		var present int
		e = p.QueryRow(ctx, `SELECT s.source_tag,(SELECT count(*) FROM panel.river_job j WHERE j.kind='geo_fetch' AND j.args->>'setId'=s.id::text AND j.state='available') FROM geo_sets s WHERE s.source_type='builtin' AND s.name=$1`, k).Scan(&tag, &present)
		want, _ := pinned(k)
		if e != nil || tag != want || present != 1 {
			t.Fatal("wrong pinned release / job", k, present, e)
		}
	}
}
