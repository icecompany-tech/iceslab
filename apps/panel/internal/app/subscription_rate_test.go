package app

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSubscriptionRate(t *testing.T) {
	now := time.Unix(123, 0)
	h := limitSubscription(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }), "/v", 120, 30, func() time.Time { return now })
	request := func(peer, path string, want int, code string) {
		t.Helper()
		r := httptest.NewRequest("GET", "/v/"+path, nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-For", "192.0.2.99")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || (code != "" && (!strings.Contains(w.Body.String(), "\""+code+"\"") || w.Header().Get("Retry-After") != "60")) {
			t.Fatalf("got status %d, want %d and %s", w.Code, want, code)
		}
	}
	const ip = "127.0.0.1:80"
	for range 30 {
		request(ip, "abc", 204, "")
	}
	request("127.0.0.1:81", "%61bc/clash", 429, "RATE_LIMITED")
	request("127.0.0.2:80", "abc", 204, "")
	for i := 31; i < 120; i++ {
		request(ip, strconv.Itoa(i), 204, "")
	}
	request(ip, "xyz", 429, "RATE_LIMIT")
	now = now.Add(time.Minute)
	request(ip, "abc", 204, "")
}
func TestSubscriptionPeer(t *testing.T) {
	for _, tc := range []struct {
		peer, want string
		hops       int
	}{
		{"127.0.0.1:80", "127.0.0.1:80", 0},
		{"192.0.2.1:80", "192.0.2.1:80", 1},
		{"127.0.0.1:80", "192.0.2.2:80", 1},
	} {
		r := httptest.NewRequest("GET", "/sub/a", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Forwarded-For", "192.0.2.3, 192.0.2.2")
		var got string
		subscriptionPeer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.RemoteAddr }), tc.hops).ServeHTTP(httptest.NewRecorder(), r)
		if got != tc.want || r.RemoteAddr != tc.peer {
			t.Fatal("unexpected peer")
		}
	}
}
