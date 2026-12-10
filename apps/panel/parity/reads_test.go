package parity_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// The reads of C2 slice 1 (docs/plan/blackhole/bets/c2-core.md): every GET of the
// core against the answers the old backend gave on the same copy of the base.
//
//	READS_DATABASE_URL  the copy
//	READS_ANSWERS       answers.json of the read pass (it holds keys: never in git)
//	READS_STRICT_ORDER  set to 1 to compare every array in wire order
//	READS_REDIS_URL     the Redis the read pass ran on (number 7 of parity/copy/run.ps1)
//
// Without them it skips. It reports routes and field paths, never values.

type readAnswer struct {
	Route    string `json:"route"`
	URL      string `json:"url"`
	Status   int    `json:"status"`
	Body     any    `json:"body"`
	wireBody string
}

// frozenNow is the instant the read pass froze its clock at (parity/copy/guard.ts:106).
var frozenNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

var pathIndex = regexp.MustCompile(`\[\d+\]`)

func normalise(v any, path string, ordering map[string]readArrayOrder) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalise(e, path+"[]", ordering)
		}
		if order := ordering[path]; order != nil {
			order(out)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = normalise(e, path+"."+k, ordering)
		}
		return out
	}
	return v
}

func canonical(v any) string {
	blob, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(blob)
}

// differs lists the paths where two decoded answers part, without the values.
func differs(a, b any, path string, out map[string]bool) {
	textA, textAOK := a.(readNonJSONBody)
	textB, textBOK := b.(readNonJSONBody)
	if textAOK || textBOK {
		if !textAOK || !textBOK || textA != textB {
			out[path] = true
		}
		return
	}
	switch x := a.(type) {
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			out[path+" (shape or length)"] = true
			return
		}
		for i := range x {
			differs(x[i], y[i], path+"[]", out)
		}
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			out[path+" (shape)"] = true
			return
		}
		for k := range x {
			if _, ok := y[k]; !ok {
				out[path+"."+k+" (only old)"] = true
				continue
			}
			differs(x[k], y[k], path+"."+k, out)
		}
		for k := range y {
			if _, ok := x[k]; !ok {
				out[path+"."+k+" (only new)"] = true
			}
		}
	default:
		if canonical(a) != canonical(b) {
			out[path] = true
		}
	}
}

// readPassSession stands in for the signed operator session used by read-pass.ts.
type readPassSession struct{}

func (readPassSession) Verify(context.Context, auth.Credentials) (kernel.Principal, *kernel.Refusal) {
	return kernel.Principal{AdminID: "read-pass", Role: "admin"}, nil
}

func TestReads(t *testing.T) {
	dsn, answersFile := os.Getenv("READS_DATABASE_URL"), os.Getenv("READS_ANSWERS")
	if dsn == "" && answersFile == "" {
		t.Skip("READS_DATABASE_URL, READS_ANSWERS: needs a copy of the base and a read pass over it")
	}
	if dsn == "" || answersFile == "" {
		t.Fatal("set both READS_DATABASE_URL and READS_ANSWERS for the read pass")
	}
	raw, err := os.ReadFile(answersFile)
	if err != nil {
		t.Fatal(err)
	}
	answers, err := decodeReadAnswers(raw)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	redisURL := os.Getenv("READS_REDIS_URL")
	if redisURL == "" {
		t.Fatal("READS_REDIS_URL: the reads of what the nodes said need the Redis the read pass ran on")
	}
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(opts)
	defer rdb.Close()
	mux := app.ShadowRoutes(pool, rdb, kernel.FixedClock(frozenNow), stubAgent{}, "parity", readPassSession{})
	if err := validateReadCoverage(answers, mux.Handles); err != nil {
		t.Fatal(err)
	}
	pools := indexReadHopPools(answers)

	type tally struct {
		total, equal int
		paths        map[string]bool
		statuses     map[string]bool
	}
	routes := map[string]*tally{}
	delegated := 0
	for _, a := range answers {
		if a.Route == delegatedReadRoute {
			delegated++
			continue
		}
		req := httptest.NewRequest(http.MethodGet, a.URL, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		body, err := decodeReadBody(rec.Body.Bytes(), rec.Header().Get("Content-Type"))
		if err != nil {
			t.Errorf("invalid Go HTTP body for %s: %v", a.Route, err)
			continue
		}
		s := routes[a.Route]
		if s == nil {
			s = &tally{paths: map[string]bool{}, statuses: map[string]bool{}}
			routes[a.Route] = s
		}
		s.total++
		reportPageProbe(t, req, a, rec.Code, body)
		sets := readPassOrder(a.Route, req.URL, pools)
		want, got := normalise(a.Body, "body", sets), normalise(body, "body", sets)
		if rec.Code != a.Status {
			s.statuses[fmt.Sprintf("%d != %d", a.Status, rec.Code)] = true
			continue
		}
		paths := map[string]bool{}
		differs(want, got, "body", paths)
		if len(paths) == 0 {
			s.equal++
			continue
		}
		for p := range paths {
			s.paths[pathIndex.ReplaceAllString(p, "[]")] = true
		}
	}

	names := make([]string, 0, len(routes))
	for r := range routes {
		names = append(names, r)
	}
	slices.Sort(names)
	requests, equal := 0, 0
	for _, r := range names {
		s := routes[r]
		requests += s.total
		equal += s.equal
		line := fmt.Sprintf("%s: %d of %d", r, s.equal, s.total)
		if len(s.statuses) > 0 {
			line += " | status old != new: " + strings.Join(keys(s.statuses), ", ")
		}
		if len(s.paths) > 0 {
			line += " | paths: " + strings.Join(keys(s.paths), " ")
		}
		t.Log(line)
		if s.equal != s.total {
			t.Errorf("%s differs", r)
		}
	}
	t.Logf("routes on Go %d of %d, requests equal %d of %d; delegated to Fastify: %s (%d requests)",
		len(names), len(shadowReadRoutes)+1, equal, requests, delegatedReadRoute, delegated)
}

func reportPageProbe(t *testing.T, req *http.Request, a readAnswer, status int, body any) {
	t.Helper()
	if a.Route != "GET /api/users" && a.Route != "GET /api/nodes" {
		return
	}
	query := req.URL.Query()
	page, limit := query.Get("page"), query.Get("limit")
	switch page {
	case "2147483649", "4294967296", "4294967297", "9007199254740991":
	default:
		return
	}
	if limit != "1" && limit != "100" && limit != "500" {
		return
	}
	resource := strings.TrimPrefix(a.Route, "GET /api/")
	outcome := func(payload any) string {
		envelope, _ := payload.(map[string]any)
		if rows, ok := envelope[resource].([]any); ok {
			return fmt.Sprintf("%d rows", len(rows))
		}
		if code, ok := envelope["error"].(string); ok && readErrorCode.MatchString(code) {
			return code
		}
		return "unexpected shape"
	}
	t.Logf("page %s page=%s limit=%s: Fastify %d %s; Go %d %s",
		resource, page, limit, a.Status, outcome(a.Body), status, outcome(body))
}

var readErrorCode = regexp.MustCompile("^[A-Z][A-Z_]{1,47}$")

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
