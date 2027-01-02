package app

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRegisterHeartbeatRateLimit(t *testing.T) {
	mini := miniredis.RunT(t)
	cache := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = cache.Close() })

	routes := &Shadow{main: http.NewServeMux(), patterns: map[string]bool{}}
	registerHeartbeat(routes, Parts{Redis: cache}, nil, nil, 2, func(r *http.Request) string {
		return r.RemoteAddr
	})

	request := func(remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, heartbeatRoute, nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	for i := 0; i < 2; i++ {
		rec := request("198.51.100.10:1234")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("request %d status=%d, want 401", i+1, rec.Code)
		}
		if got := rec.Header().Get("X-RateLimit-Limit"); got != "2" {
			t.Fatalf("request %d limit=%q", i+1, got)
		}
	}
	limited := request("198.51.100.10:1234")
	if limited.Code != http.StatusTooManyRequests {
		t.Fatalf("third request status=%d, want 429", limited.Code)
	}
	if retryAfter, err := strconv.Atoi(limited.Header().Get("Retry-After")); err != nil || retryAfter < 1 {
		t.Fatalf("Retry-After=%q, err=%v", limited.Header().Get("Retry-After"), err)
	}

	independent := request("198.51.100.11:1234")
	if independent.Code != http.StatusUnauthorized {
		t.Fatalf("independent IP status=%d, want 401", independent.Code)
	}

	mini.FastForward(time.Minute)
	reset := request("198.51.100.10:1234")
	if reset.Code != http.StatusUnauthorized {
		t.Fatalf("request after window status=%d, want 401", reset.Code)
	}
}
