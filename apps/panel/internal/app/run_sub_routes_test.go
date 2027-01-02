package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestSubListenLoopbackClassification(t *testing.T) {
	for _, tc := range []struct {
		listen string
		want   bool
	}{
		{"127.0.0.1:3100", true},
		{"[::1]:3100", true},
		{"0.0.0.0:3100", false},
		{"192.0.2.10:3100", false},
		{"[2001:db8::10]:3100", false},
		{"localhost:3100", false},
		{"127.0.0.1", false},
	} {
		t.Run(tc.listen, func(t *testing.T) {
			if got := subListenIsLoopback(tc.listen); got != tc.want {
				t.Fatalf("subListenIsLoopback(%q)=%t, want %t", tc.listen, got, tc.want)
			}
		})
	}
}

func TestSubRoutesLoopbackAndLivenessOnly(t *testing.T) {
	m := mirror.New(kernel.SystemClock{})
	calledSubscription, calledPage := false, false
	subscription := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calledSubscription = true
		w.WriteHeader(http.StatusNoContent)
	})
	page := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calledPage = true
		w.WriteHeader(http.StatusCreated)
	})

	full := subRouteHandler(true, m, "test", nil, nil, "/connect", subscription, page)
	for _, tc := range []struct {
		path     string
		status   int
		wantSub  bool
		wantPage bool
	}{
		{livenessPath, http.StatusOK, false, false},
		{"/connect/client", http.StatusNoContent, true, false},
		{publicPagePath, http.StatusCreated, false, true},
	} {
		calledSubscription, calledPage = false, false
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		w := httptest.NewRecorder()
		full.ServeHTTP(w, r)
		if w.Code != tc.status || calledSubscription != tc.wantSub || calledPage != tc.wantPage {
			t.Fatalf("full route %s: status=%d sub=%t page=%t", tc.path, w.Code, calledSubscription, calledPage)
		}
	}

	liveOnly := subRouteHandler(false, m, "test", nil, nil, "/connect", subscription, page)
	for _, path := range []string{livenessPath, "/connect/client", publicPagePath} {
		calledSubscription, calledPage = false, false
		w := httptest.NewRecorder()
		liveOnly.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		wantStatus := http.StatusOK
		if path != livenessPath {
			wantStatus = http.StatusNotFound
		}
		if w.Code != wantStatus || calledSubscription || calledPage {
			t.Fatalf("liveness-only route %s: status=%d sub=%t page=%t", path, w.Code, calledSubscription, calledPage)
		}
	}
}
