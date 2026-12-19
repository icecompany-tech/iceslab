package system

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestReleasePrecedence(t *testing.T) {
	for _, tc := range []struct {
		latest, current string
		want            bool
	}{
		{"v0.1.5", "0.1.4", true}, {"0.3.1", "0.3.1+dev", false}, {"0.3.1+dev", "0.3.1", false},
		{"0.3.0", "0.3.0-rc.2", true}, {"0.3.0-rc.2", "0.3.0", false}, {"0.3.0-rc.10", "0.3.0-rc.2", true},
		{"0.2", "0.1.9", true}, {"0.1", "0.1.0", false}, {"1.0.0-beta.2", "1.0.0-beta.11", false},
		{"1.0.0-alpha.1", "1.0.0-alpha", true}, {"1.0.0-alpha.beta", "1.0.0-alpha.1", true},
	} {
		if got := newer(tc.latest, tc.current); got != tc.want {
			t.Errorf("latest=%s current=%s: got %v", tc.latest, tc.current, got)
		}
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestIndependentReleaseAndStarRefresh(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	s := NewReleases("1.0.0-rc.1", "fixture/panel", "test-key")
	s.clock = kernel.FixedClock(now)
	var calls atomic.Int32
	var releaseDown atomic.Bool
	s.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer test-key" {
			return nil, fmt.Errorf("unexpected request")
		}
		status := http.StatusOK
		var body string
		switch r.URL.Path {
		case "/repos/fixture/panel/releases/latest":
			if releaseDown.Load() {
				status = http.StatusServiceUnavailable
			}
			body = `{"tag_name":" v1.0.0 ","html_url":"https://example.test/release"}`
		case "/repos/fixture/panel":
			body = `{"stargazers_count":0}`
		default:
			return nil, fmt.Errorf("unexpected path")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	var group sync.WaitGroup
	for range 10 {
		group.Go(func() {
			got := s.info()
			if !got.UpdateAvailable || got.Latest == nil || *got.Latest != "v1.0.0" || got.ReleaseURL == nil || got.Stars == nil || *got.Stars != 0 || got.CheckedAt != "2026-12-04T09:00:00.000Z" {
				t.Error("incomplete version metadata")
			}
		})
	}
	group.Wait()
	releaseDown.Store(true)
	s.clock = kernel.FixedClock(now.Add(6*time.Hour - time.Nanosecond))
	if !s.info().UpdateAvailable || calls.Load() != 2 {
		t.Fatal("refreshed within cache TTL")
	}
	s.clock = kernel.FixedClock(now.Add(6 * time.Hour))
	got := s.info()
	if got.Latest != nil || got.ReleaseURL != nil || got.UpdateAvailable || got.Stars == nil || *got.Stars != 0 || calls.Load() != 4 {
		t.Fatal("failed release request lost independent repository metadata")
	}
}
