package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestInstallIPCacheAndOverride(t *testing.T) {
	var calls atomic.Int32
	var now = time.Unix(0, 0)
	first := make(chan struct{})
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(first)
			<-release
		}
		_, _ = fmt.Fprintln(w, "192.0.2.3")
	}))
	defer ts.Close()
	ip := newInstallPanelIP("")
	ip.urls = []string{ts.URL}
	ip.now = func() time.Time { return now }
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := ip.resolve(t.Context()); got != "192.0.2.3" {
				t.Error("unexpected probe result")
			}
		}()
	}
	<-first
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("got %d egress probes", n)
	}
	now = now.Add(30*time.Minute - time.Nanosecond)
	_ = ip.resolve(t.Context())
	if calls.Load() != 1 {
		t.Fatal("cache expired early")
	}
	now = now.Add(time.Nanosecond)
	_ = ip.resolve(t.Context())
	if calls.Load() != 2 {
		t.Fatal("stale egress address")
	}
	ip = newInstallPanelIP("2001:db8::1")
	ip.urls = []string{ts.URL}
	if ip.resolve(context.Background()) != "2001:db8::1" || calls.Load() != 2 {
		t.Fatal("override was not used")
	}
}
func TestInstallIPRetriesUnavailableProbe(t *testing.T) {
	var n atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			_, _ = fmt.Fprint(w, "unavailable")
			return
		}
		_, _ = fmt.Fprintln(w, "2001:db8::2")
	}))
	defer ts.Close()
	ip := newInstallPanelIP("")
	ip.urls = []string{ts.URL}
	if ip.resolve(t.Context()) != "" || ip.resolve(t.Context()) != "2001:db8::2" {
		t.Fatal("invalid or negatively cached probe")
	}
}
