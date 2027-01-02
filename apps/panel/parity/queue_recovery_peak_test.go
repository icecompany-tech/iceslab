package parity_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

type peakReader struct{ endpoint, control, base, optional, port string }

// Both roster states are legal while the operator edit is propagating.
// Every response must still contain the independent control and the right owner.
func (r peakReader) roster(body string) (old, ok bool) {
	var control, base bool
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		u, err := url.Parse(strings.TrimSpace(line))
		if err != nil || u.Scheme != "vless" || u.Hostname() != "127.0.0.1" || u.User == nil {
			return false, false
		}
		id := u.User.Username()
		switch {
		case u.Port() == "444" && !control && id == r.control:
			control = true
		case u.Port() == r.port && u.Query().Get("security") == "none" && u.Query().Get("type") == "raw":
			switch {
			case !base && id == r.base:
				base = true
			case !old && r.optional != "" && id == r.optional:
				old = true
			default:
				return false, false
			}
		default:
			return false, false
		}
	}
	return old, control && base
}

func TestPeakRosterIsolation(t *testing.T) {
	makeLine := func(id, port string) string {
		return "vless://" + id + "@127.0.0.1:" + port + "?type=raw&security=none"
	}
	a := peakReader{control: uuid.NewString(), base: uuid.NewString(), optional: uuid.NewString(), port: "443"}
	b := peakReader{control: uuid.NewString(), base: uuid.NewString(), port: "443"}
	base := makeLine(a.base, "443")
	control := makeLine(a.control, "444")
	old := makeLine(a.optional, "443")
	fresh := base + "\n" + control
	both := fresh + "\n" + old
	neighbor := makeLine(b.control, "444") + "\n" + makeLine(b.base, "443")
	if prior, ok := a.roster(both); !prior || !ok {
		t.Fatal("prior A")
	}
	if prior, ok := a.roster(fresh); prior || !ok {
		t.Fatal("current A")
	}
	if prior, ok := b.roster(neighbor); prior || !ok {
		t.Fatal("current B")
	}
	for i, raw := range []string{"", base, control, old + "\n" + control, both + "\n" + old, fresh + "\n" + base, neighbor, strings.Replace(fresh, a.control, b.control, 1), strings.Replace(fresh, "security=none", "security=tls", 1), strings.Replace(fresh, "127.0.0.1", "127.0.0.2", 1)} {
		if _, ok := a.roster(raw); ok {
			t.Fatalf("invalid roster case %d", i)
		}
	}
	if _, ok := b.roster(neighbor + "\n" + old); ok {
		t.Fatal("B inherited A route")
	}
}

type peakSample struct {
	scheduled, started, done time.Time
	old, valid               bool
	failure                  peakFailureClass
	code                     int
}

type peakFailureClass uint8

const (
	peakUnknownState peakFailureClass = iota
	peakTransportRequest
	peakStatusNon200
	peakBodyReadOversize
	peakRosterInvalid
	peakSkippedSlot
	peakNoFailure
	peakFailureClassCount
)

func classifyPeakSample(s peakSample) peakFailureClass {
	if s.failure >= peakTransportRequest && s.failure <= peakSkippedSlot {
		return s.failure
	}
	if s.failure != peakUnknownState {
		return peakUnknownState
	}
	if s.valid && s.code == http.StatusOK {
		return peakNoFailure
	}
	switch {
	case s.code == 0:
		return peakUnknownState
	case s.code != http.StatusOK:
		return peakStatusNon200
	default:
		return peakRosterInvalid
	}
}

func peakFailureCounts(samples []peakSample) [peakFailureClassCount]int {
	var counts [peakFailureClassCount]int
	for _, sample := range samples {
		counts[classifyPeakSample(sample)]++
	}
	return counts
}

func (r peakReader) fetch(ctx context.Context, client *http.Client, agent string, s *peakSample) {
	s.started = time.Now()
	defer func() { s.done = time.Now() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.endpoint, nil)
	if err != nil {
		s.failure = peakTransportRequest
		return
	}
	req.Header.Set("User-Agent", agent)
	req.Header.Set("X-Hwid", "e4-product-access-device")
	resp, err := client.Do(req)
	if err != nil {
		s.failure = peakTransportRequest
		return
	}
	defer resp.Body.Close()
	s.code = resp.StatusCode
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if s.code != http.StatusOK {
		s.failure = peakStatusNon200
		return
	}
	if err != nil || len(body) > 65536 {
		s.failure = peakBodyReadOversize
		return
	}
	s.old, s.valid = r.roster(string(body))
	if !s.valid {
		s.failure = peakRosterInvalid
		return
	}
}

type peakHealth struct {
	FetchWrites                                                                *int
	FetchJournalFailed                                                         *bool
	FetchPending, FetchWriting, FetchUncertain, FetchWriteErrors, FetchRefused int
	JournalCapacity, JournalPending, JournalDropped                            int
}

func peakReadHealth(ctx context.Context, client *http.Client, origin string, capacity int) (peakHealth, bool) {
	var h peakHealth
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/-/live", nil)
	if err != nil {
		return h, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return h, false
	}
	defer resp.Body.Close()
	ok := resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(&h) == nil && h.FetchWrites != nil && h.FetchJournalFailed != nil && !*h.FetchJournalFailed && h.JournalCapacity == capacity && h.FetchUncertain == 0 && h.FetchWriteErrors == 0 && h.FetchRefused == 0 && h.JournalDropped == 0
	return h, ok
}

type peakStage struct {
	name          string
	rate, seconds int
}

func (p peakStage) count() int { return p.rate * p.seconds }

// Arrivals are scheduled independently of response time. Missing slots count
// as failures and latency includes dispatch lag (no coordinated omission).
func (p peakStage) report(t *testing.T, samples []peakSample) {
	counts := peakFailureCounts(samples)
	failed := len(samples) - counts[peakNoFailure]
	var lag time.Duration
	latency := make([]time.Duration, len(samples))
	for i, s := range samples {
		lag = max(lag, s.started.Sub(s.scheduled))
		latency[i] = s.done.Sub(s.scheduled)
	}
	slices.Sort(latency)
	pct := func(p int) time.Duration { return latency[(len(latency)*p+99)/100-1] }
	fmt.Printf("L1 %s %d %d p50_us=%d p95_us=%d p99_us=%d max_us=%d dispatch_us=%d errors=%d\n", p.name, p.rate, p.count(), pct(50).Microseconds(), pct(95).Microseconds(), pct(99).Microseconds(), pct(100).Microseconds(), lag.Microseconds(), failed)
	if failed != 0 {
		t.Errorf("peak %s errors=%d", p.name, failed)
	}
	if counts[peakTransportRequest] != 0 {
		t.Errorf("peak %s transport_request=%d", p.name, counts[peakTransportRequest])
	}
	if counts[peakStatusNon200] != 0 {
		t.Errorf("peak %s status_non200=%d", p.name, counts[peakStatusNon200])
	}
	if counts[peakBodyReadOversize] != 0 {
		t.Errorf("peak %s body_read_oversize=%d", p.name, counts[peakBodyReadOversize])
	}
	if counts[peakRosterInvalid] != 0 {
		t.Errorf("peak %s roster_invalid=%d", p.name, counts[peakRosterInvalid])
	}
	if counts[peakSkippedSlot] != 0 {
		t.Errorf("peak %s skipped_slot=%d", p.name, counts[peakSkippedSlot])
	}
	if counts[peakUnknownState] != 0 {
		t.Errorf("peak %s unknown_state=%d", p.name, counts[peakUnknownState])
	}
	if pct(99) >= time.Second {
		t.Errorf("peak %s p99_ms=%d", p.name, pct(99).Milliseconds())
	}
	if lag >= time.Second {
		t.Errorf("peak %s dispatch_ms=%d", p.name, lag.Milliseconds())
	}
}

type peakRoundTripFunc func(*http.Request) (*http.Response, error)

func (f peakRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type peakErrorBody struct{}

func (peakErrorBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (peakErrorBody) Close() error             { return nil }

func TestPeakFailureClassification(t *testing.T) {
	cases := []struct {
		sample peakSample
		want   peakFailureClass
	}{
		{sample: peakSample{}, want: peakUnknownState},
		{sample: peakSample{failure: peakTransportRequest}, want: peakTransportRequest},
		{sample: peakSample{code: http.StatusOK, valid: true}, want: peakNoFailure},
		{sample: peakSample{code: http.StatusBadGateway}, want: peakStatusNon200},
		{sample: peakSample{failure: peakBodyReadOversize}, want: peakBodyReadOversize},
		{sample: peakSample{failure: peakRosterInvalid}, want: peakRosterInvalid},
		{sample: peakSample{failure: peakSkippedSlot}, want: peakSkippedSlot},
		{sample: peakSample{failure: peakNoFailure}, want: peakUnknownState},
		{sample: peakSample{code: http.StatusBadGateway, valid: true}, want: peakStatusNon200},
	}
	for i, testCase := range cases {
		if got := classifyPeakSample(testCase.sample); got != testCase.want {
			t.Errorf("classification case %d=%d want=%d", i, got, testCase.want)
		}
	}
	var non200ReadError peakSample
	peakReader{endpoint: "http://unit.invalid"}.fetch(context.Background(), &http.Client{
		Transport: peakRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: peakErrorBody{}, Request: req}, nil
		}),
	}, "unit", &non200ReadError)
	if non200ReadError.code != http.StatusServiceUnavailable || classifyPeakSample(non200ReadError) != peakStatusNon200 {
		t.Error("non-200 read error was not classified as status_non200")
	}
	mixed := peakFailureCounts([]peakSample{
		{},
		{failure: peakTransportRequest},
		{code: http.StatusOK, valid: true},
		non200ReadError,
		{failure: peakBodyReadOversize},
		{failure: peakRosterInvalid},
		{failure: peakSkippedSlot},
		{code: http.StatusServiceUnavailable, valid: true},
	})
	want := [peakFailureClassCount]int{
		peakUnknownState:     1,
		peakTransportRequest: 1,
		peakStatusNon200:     2,
		peakBodyReadOversize: 1,
		peakRosterInvalid:    1,
		peakSkippedSlot:      1,
		peakNoFailure:        1,
	}
	if mixed != want {
		t.Errorf("mixed classification=%v want=%v", mixed, want)
	}
}

// This is a short isolated functional rehearsal, not the distributed B2 load test.
func checkQueueRecoveryAfterPeak(t *testing.T, f productAccessOperator, x productAccessFixture, issued map[string]string, revoke func()) {
	readers := [2]peakReader{
		{base: issued["A0002"], optional: issued["A1702"]},
		{base: issued["B0001"]},
	}
	for i, user := range []uuid.UUID{x.userA, x.userB} {
		var token string
		if f.pool.QueryRow(f.ctx, "SELECT subscription_token,xray_uuid::text FROM users WHERE id=$1", user).Scan(&token, &readers[i].control) != nil || token == "" {
			t.Fatal("peak reader")
		}
		readers[i].endpoint = f.sub.PublicOrigin + "/sub/" + url.PathEscape(token) + "/raw"
		readers[i].port = fmt.Sprint(x.portA)
	}
	prefix := "L1-" + uuid.NewString() + "-"
	stages := []peakStage{{"background", 88, 3}, {"peak", 527, 12}, {"recovery", 88, 5}}
	transport := &http.Transport{MaxIdleConns: 256, MaxIdleConnsPerHost: 256}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithCancel(f.ctx)
	health := func() (peakHealth, bool) {
		return peakReadHealth(ctx, client, f.sub.PublicOrigin, f.sub.JournalCapacity)
	}
	initial, ok := health()
	if !ok {
		cancel()
		t.Fatal("peak initial health")
	}
	start := time.Now().Add(100 * time.Millisecond)
	end := start
	var samples []peakSample
	for _, p := range stages {
		for i := 0; i < p.count(); i++ {
			samples = append(samples, peakSample{scheduled: end.Add(time.Duration(i) * time.Second / time.Duration(p.rate))})
		}
		end = end.Add(time.Duration(p.seconds) * time.Second)
	}
	highStart := start.Add(time.Duration(stages[0].seconds) * time.Second)
	highEnd := highStart.Add(time.Duration(stages[1].seconds) * time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	var pending, touches int
	var unhealthy bool
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				if !now.Before(end) {
					return
				}
				h, ok := health()
				if !ok {
					unhealthy = true
					return
				}
				pending = max(pending, h.FetchPending)
				touches = max(touches, h.JournalPending)
			}
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		var active sync.WaitGroup
		defer active.Wait()
		slots := make(chan struct{}, 256)
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		for i := range samples {
			s := &samples[i]
			timer.Reset(time.Until(s.scheduled))
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			select {
			case slots <- struct{}{}:
				active.Add(1)
				go func() {
					defer active.Done()
					defer func() { <-slots }()
					readers[i%2].fetch(ctx, client, prefix+strconv.Itoa(i), s)
				}()
			default:
				s.started = time.Now()
				s.done = s.started
				s.failure = peakSkippedSlot
			}
		}
	}()
	select {
	case <-ctx.Done():
		t.Fatal("peak context")
	case <-time.After(time.Until(highStart.Add(3 * time.Second))):
	}
	edit := time.Now()
	revoke() // returns only after the new River receipt and the Xray traffic probes
	verified := time.Now()
	wg.Wait()
	var overlap [2]int
	var before, after int
	for i, s := range samples {
		if s.started.Before(highStart) || !s.done.Before(highEnd) || !s.valid {
			continue
		}
		switch {
		case s.done.Before(edit):
			before++
		case s.started.After(verified):
			after++
		case !s.started.Before(edit) && !s.done.After(verified):
			overlap[i%2]++
		}
	}
	offset := 0
	for _, p := range stages {
		p.report(t, samples[offset:offset+p.count()])
		offset += p.count()
	}
	if t.Failed() {
		t.FailNow()
	}
	if unhealthy || before == 0 || after == 0 || overlap[0] == 0 || overlap[1] == 0 || !verified.Before(highEnd) {
		t.Fatalf("peak overlap before=%d during=%d,%d after=%d health=%t revoke_ms=%d", before, overlap[0], overlap[1], after, !unhealthy, verified.Sub(edit).Milliseconds())
	}
	for i, s := range samples {
		if i%2 == 0 && (s.done.Before(edit) && !s.old || s.started.After(verified) && s.old) {
			t.Fatalf("peak stale roster sample=%d", i)
		}
	}
	for {
		h, ok := health()
		if !ok || time.Since(end) > 10*time.Second {
			t.Fatalf("peak drain health=%t pending=%d writing=%d touches=%d", ok, h.FetchPending, h.FetchWriting, h.JournalPending)
		}
		var idle bool
		if f.pool.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM panel.river_job WHERE queue='memberships' AND state!='completed')").Scan(&idle) != nil {
			t.Fatal("peak membership queue")
		}
		if idle && h.FetchPending == 0 && h.FetchWriting == 0 && h.JournalPending == 0 && *h.FetchWrites >= *initial.FetchWrites+len(samples) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	drain := max(0, time.Since(end).Milliseconds())
	names, err := os.ReadDir(f.sub.FetchJournalDir)
	if err != nil || len(names) != 0 {
		t.Fatal("peak unconfirmed history files")
	}
	// Match each unique request to its intended owner, not just a total.
	var exact bool
	if f.pool.QueryRow(ctx, `WITH expected AS (
 SELECT $1::text||i::text AS ua, CASE WHEN i%2=0 THEN $2::uuid ELSE $3::uuid END AS owner
 FROM generate_series(0,$4::int-1) i)
 SELECT count(*)=$4 AND count(DISTINCT user_agent)=$4 AND count(e.ua)=$4
 FROM subscription_request_history r LEFT JOIN expected e ON e.ua=r.user_agent AND r.user_id=e.owner AND r.format='raw'
 WHERE r.user_agent LIKE $1||'%'`, prefix, x.userA, x.userB, len(samples)).Scan(&exact) != nil || !exact {
		t.Fatal("peak history identity mismatch")
	}
	code, list := f.request(t, true, http.MethodGet, "/api/dashboard/subscription-requests?days=1&limit=1&search="+prefix, nil, f.origin)
	if code != 200 || mapInt64(list, "total") != int64(len(samples)) || mapInt64(list, "users") != 2 {
		t.Fatalf("peak dashboard status=%d total=%d users=%d", code, mapInt64(list, "total"), mapInt64(list, "users"))
	}
	fmt.Printf("L1 verified history=%d users=2 pending_max=%d touch_max=%d revoke_ms=%d drain_ms=%d overlap=%d\n", len(samples), pending, touches, verified.Sub(edit).Milliseconds(), drain, overlap[0]+overlap[1])
}
