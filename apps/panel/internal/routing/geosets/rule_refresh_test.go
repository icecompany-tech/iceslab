package geosets

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
)

type ruleFixtureTransport func(*http.Request) (*http.Response, error)

func (f ruleFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type ruleFixtureRetry struct{}

// Longer than River's scheduler interval so the durable retry is observable.
func (ruleFixtureRetry) NextRetry(*rivertype.JobRow) time.Time {
	return time.Now().Add(10 * time.Second)
}

func ruleFixture(body string) *http.Client {
	c := geoClientFor(CheckRuleURL, allowedRuleIP)
	c.Transport = ruleFixtureTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() != "fixture.invalid" {
			return nil, errors.New("unexpected fixture destination")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	return c
}

func TestRuleSourceValidation(t *testing.T) {
	ctx := t.Context()
	for _, target := range []string{"http://fixture.invalid/list", "https://127.0.0.1/list", "https://192.0.2.1/list", "https://user@fixture.invalid/list", "https://fixture.invalid/list#part"} {
		if CheckRuleURL(target) == nil {
			t.Fatal("unsafe URL accepted")
		}
	}
	for _, tc := range []struct {
		body, kind string
	}{
		{" domain:safe.invalid\r\nfull:Exact.invalid\nkeyword:test\nregexp:^example\\.invalid$\n", "geosite"},
		{"192.0.2.1\n2001:db8::/32\n", "geoip"},
		{"\n", "geoip"},
	} {
		got := fetchRuleSource(ctx, ruleFixture(tc.body), "https://fixture.invalid/list", tc.kind)
		idx, err := routing.ParseGeoDat(got.dat, tc.kind)
		if got.broken != "" || err != nil {
			t.Fatalf("invalid compiled fixture: %v", err)
		}
		if _, found, err := idx.RuleSet(got.dat, "LIST"); !found || err != nil {
			t.Fatal("missing compiled LIST", err)
		}
	}
	for _, text := range []string{"bad:private.invalid", "\xff", strings.Repeat("x", ruleSourceLimit+1), "regexp:(?=test)", "keyword:two words", "192.0.2.1"} {
		got := fetchRuleSource(ctx, ruleFixture(text), "https://fixture.invalid/list", "geosite")
		if got.broken == "" || len(got.dat) != 0 || strings.Contains(got.broken, "private.invalid") {
			t.Fatal("invalid input published or exposed in an error")
		}
	}
	redirect := ruleFixtureTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" {
			t.Error("transport received a downgrade redirect")
		}
		return &http.Response{StatusCode: http.StatusFound, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{"Location": {"http://fixture.invalid/insecure"}}}, nil
	})
	client := geoClientFor(CheckRuleURL, allowedRuleIP)
	client.Transport = redirect
	if got := fetchRuleSource(ctx, client, "https://fixture.invalid/list", "geosite"); got.broken == "" {
		t.Fatal("accepted downgrade redirect")
	}
}

func TestRuleRefreshRiverRetryAndSchedule(t *testing.T) {
	dsn := os.Getenv("ICESLAB_RULE_REFRESH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback iceslab_rule_refresh_test PostgreSQL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Port() == "" || u.Path != "/iceslab_rule_refresh_test" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("expected a dedicated loopback rule refresh database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open test database")
	}
	t.Cleanup(db.Close)
	var fresh bool
	if err := db.QueryRow(ctx, "SELECT current_database() = 'iceslab_rule_refresh_test' AND to_regclass('public.geo_sets') IS NULL").Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected a fresh rule refresh fixture")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), logger); err != nil {
		t.Fatal("bootstrap rule refresh database", err)
	}
	if _, err := db.Exec(ctx, "CREATE TABLE rule_refresh_test_effect(set_id uuid PRIMARY KEY)"); err != nil {
		t.Fatal("create refresh effect fixture", err)
	}
	slot := time.Now().UTC().Truncate(time.Second)
	mkSource := func(source, name string, address *string, hours int) uuid.UUID {
		t.Helper()
		id := uuid.New()
		var ruleName *string
		if source != "url" {
			ruleName = &name
		}
		_, err := db.Exec(ctx, `INSERT INTO geo_sets(id,name,kind,source_type,rule_name,url,status,refresh_hours,updated_at)
			VALUES ($1,$2,'geosite',$3,$4,$5,'verified',$6,now())`, id, name, source, ruleName, address, hours)
		if err != nil {
			t.Fatal("insert synthetic Geo source", err)
		}
		return id
	}
	addr := "https://fixture.invalid/list"
	id := mkSource("rule-url", "scheduled-rule", &addr, 24)
	disabled := mkSource("rule-url", "disabled-rule", &addr, 0)
	missing := mkSource("rule-url", "missing-rule", nil, 24)
	manual := mkSource("rule-manual", "manual-rule", nil, 24)
	ordinary := mkSource("url", "ordinary-url", &addr, 24)
	assertSchedule := func(want int) {
		t.Helper()
		got, err := EnqueueDue(ctx, db, slot)
		if err != nil || got != want {
			t.Fatalf("scheduled %d, expected %d: %v", got, want, err)
		}
	}
	assertSchedule(2)
	assertSchedule(0)
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return EnqueueRuleFetch(ctx, db, tx, id) }); err != nil {
		t.Fatal("manual refresh could not join scheduled job", err)
	}
	assertSchedule(0)
	for _, absent := range []uuid.UUID{disabled, missing, manual} {
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE args->>'setId' = $1", absent.String()).Scan(&n); err != nil || n != 0 {
			t.Fatal("excluded source queued", err)
		}
	}

	var calls atomic.Int32
	source := ruleFixture(" domain:one.invalid\r\nfull:two.invalid\n")
	first := true
	start := func() *river.Client[pgx.Tx] {
		t.Helper()
		workers := river.NewWorkers()
		service := &fetchStore{
			pool:     db,
			download: func(context.Context, downloadSpec) fetched { return fetched{Broken: "ordinary URL fixture ran"} },
			downloadRule: func(ctx context.Context, address, kind string) ruleDownload {
				calls.Add(1)
				return fetchRuleSource(ctx, source, address, kind)
			},
			onRuleChange: func(ctx context.Context, tx Tx, id uuid.UUID) error {
				if _, err := tx.Exec(ctx, "INSERT INTO rule_refresh_test_effect VALUES ($1)", id); err != nil {
					return err
				}
				if first {
					return errors.New("synthetic failure after publication and effect")
				}
				return nil
			},
		}
		river.AddWorker(workers, &fetchWorker{service: service})
		client, err := river.NewClient(riverpgxv5.New(db), &river.Config{
			Schema: "panel", Logger: logger, Workers: workers, Queues: map[string]river.QueueConfig{geoQueue: {MaxWorkers: 1}},
			FetchPollInterval: 50 * time.Millisecond, FetchCooldown: 10 * time.Millisecond,
			RetryPolicy: ruleFixtureRetry{},
		})
		if err != nil {
			t.Fatal("create test worker", err)
		}
		if err := client.Start(ctx); err != nil {
			t.Fatal("start test worker", err)
		}
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = client.StopAndCancel(stop)
		})
		return client
	}
	await := func(id uuid.UUID, state string, attempt int) {
		t.Helper()
		for {
			var count, matching int
			err := db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state::text = $2 AND attempt = $3)
				FROM panel.river_job WHERE kind = 'geo_fetch' AND args->>'setId' = $1`, id.String(), state, attempt).Scan(&count, &matching)
			if err != nil || count != 1 {
				t.Fatalf("wrong persisted job count %d: %v", count, err)
			}
			if matching == 1 {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("did not reach %s attempt %d", state, attempt)
			case <-time.After(30 * time.Millisecond):
			}
		}
	}
	one := start()
	await(id, "retryable", 1)
	if err := one.Stop(ctx); err != nil {
		t.Fatal("stop first worker", err)
	}
	var rolledBack bool
	if err := db.QueryRow(ctx, `SELECT current_version_id IS NULL AND rule_revision=0 AND
		NOT EXISTS (SELECT 1 FROM rule_refresh_test_effect) FROM geo_sets WHERE id=$1`, id).Scan(&rolledBack); err != nil || !rolledBack {
		t.Fatal("failed attempt left partial publication or effect", err)
	}
	assertSchedule(0)
	first = false
	two := start()
	await(id, "completed", 2)
	await(ordinary, "completed", 1)
	if err := two.Stop(ctx); err != nil {
		t.Fatal("stop restarted worker", err)
	}
	assertSchedule(0)
	var entries []string
	var dat []byte
	var revision int
	var status string
	if err := db.QueryRow(ctx, `SELECT s.rule_entries,s.rule_revision,s.status,b.data FROM geo_sets s
		JOIN geo_set_versions v ON v.id=s.current_version_id JOIN geo_blobs b ON b.sha256=v.sha256 WHERE s.id=$1`, id).Scan(&entries, &revision, &status, &dat); err != nil {
		t.Fatal("read published rule", err)
	}
	if !slices.Equal(entries, []string{"domain:one.invalid", "full:two.invalid"}) || revision != 1 || status != "verified" || calls.Load() != 2 || len(dat) == 0 {
		t.Fatal("rule did not publish exactly once across retry and worker restart")
	}
	var effects int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM rule_refresh_test_effect WHERE set_id=$1", id).Scan(&effects); err != nil || effects != 1 {
		t.Fatal("expected one committed redraw effect", err)
	}
	if err := db.QueryRow(ctx, "SELECT status FROM geo_sets WHERE id=$1", ordinary).Scan(&status); err != nil || status != "broken" {
		t.Fatal("ordinary URL did not go through the existing Geo fetch path", err)
	}
}
