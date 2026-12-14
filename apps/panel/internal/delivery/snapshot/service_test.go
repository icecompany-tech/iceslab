package snapshot_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

type source struct {
	mu     sync.Mutex
	users  []contract.UserRecord
	squads []contract.SquadRecord
	err    error
}

func (s *source) records(context.Context) (snapshot.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return snapshot.Snapshot{Users: s.users, Squads: s.squads}, s.err
}

func (s *source) set(users []contract.UserRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users = users
}

func newPublisher() (*snapshot.Publisher, *source) {
	src := &source{users: sample().Users, squads: sample().Squads}
	return snapshot.NewPublisher(src.records, kernel.FixedClock(time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC))), src
}

func TestCommittedEditWakesPublisherDuringBuild(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	first := true
	p := snapshot.NewPublisher(func(ctx context.Context) (snapshot.Snapshot, error) {
		data := sample()
		if first {
			first = false
			close(started)
			select {
			case <-ctx.Done():
				return snapshot.Snapshot{}, ctx.Err()
			case <-release:
			}
		} else {
			data.Users = data.Users[:1]
		}
		return data, nil
	}, kernel.SystemClock{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(ctx, time.Hour, func(err error) { t.Error(err) })
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first read did not start")
	}
	for range 100 {
		p.RequestRefresh()
	}
	close(release)
	current, ok := p.Await(ctx, "")
	if !ok {
		t.Fatal("no initial snapshot")
	}
	if current.Users != 1 {
		current, ok = p.Await(ctx, current.Fingerprint)
	}
	if !ok || current.Users != 1 {
		t.Fatal("edit during the first read did not trigger another read")
	}
}

func TestAReBuildOfTheSameDataChangesNothing(t *testing.T) {
	p, src := newPublisher()
	ctx := context.Background()
	if changed, err := p.Rebuild(ctx); err != nil || !changed {
		t.Fatalf("first build: %v %v", changed, err)
	}
	first := p.Current()
	if changed, err := p.Rebuild(ctx); err != nil || changed {
		t.Fatalf("same data: %v %v", changed, err)
	}
	if p.Current() != first {
		t.Fatal("the build was replaced by an equal one")
	}
	src.set(sample().Users[:1])
	if changed, err := p.Rebuild(ctx); err != nil || !changed {
		t.Fatalf("other data: %v %v", changed, err)
	}
	if p.Current().Fingerprint == first.Fingerprint || p.Current().Users != 1 {
		t.Fatalf("%+v", p.Current())
	}
}

func TestASourceThatFailsLeavesTheBuildAsItWas(t *testing.T) {
	p, src := newPublisher()
	ctx := context.Background()
	if _, err := p.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	first := p.Current()
	src.mu.Lock()
	src.err = errors.New("database away")
	src.mu.Unlock()
	if _, err := p.Rebuild(ctx); err == nil {
		t.Fatal("no error")
	}
	if p.Current() != first {
		t.Fatal("a failed read replaced the build")
	}
}

func TestAwaitAnswersAtOnceWhenTheHolderIsBehindAndWaitsWhenNot(t *testing.T) {
	p, src := newPublisher()
	ctx := context.Background()
	if _, err := p.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	fp := p.Current().Fingerprint
	if b, ok := p.Await(ctx, ""); !ok || b.Fingerprint != fp {
		t.Fatal("an empty holder gets the build at once")
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, ok := p.Await(short, fp); ok {
		t.Fatal("nothing new, and Await answered")
	}
	got := make(chan string, 1)
	go func() {
		if b, ok := p.Await(ctx, fp); ok {
			got <- b.Fingerprint
		}
	}()
	time.Sleep(20 * time.Millisecond)
	src.set(sample().Users[:1])
	if _, err := p.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-got:
		if f == fp {
			t.Fatal("woken with the old build")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the waiting holder was not woken")
	}
}

func TestTheHandlerLongPolls(t *testing.T) {
	p, src := newPublisher()
	if _, err := p.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(snapshot.Handler(p, 200*time.Millisecond))
	defer srv.Close()
	get := func(have string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		if have != "" {
			req.Header.Set("If-None-Match", `"`+have+`"`)
		}
		res, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := get("")
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	fp := p.Current().Fingerprint
	if res.StatusCode != http.StatusOK || res.Header.Get("ETag") != `"`+fp+`"` || res.Header.Get(snapshot.FormatHeader) != "1" ||
		res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	if string(body) != string(p.Current().Body) {
		t.Fatal("the body is not the build")
	}
	start := time.Now()
	res = get(fp)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotModified || res.Header.Get(snapshot.FormatHeader) != "1" || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("%d after %s: a holder that is current waits for the hold, then 304", res.StatusCode, time.Since(start))
	}
	src.set(nil)
	if _, err := p.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	res = get(fp)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%d", res.StatusCode)
	}
}
