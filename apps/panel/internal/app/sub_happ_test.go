package app

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHappSubscriptionDestinations(t *testing.T) {
	const active = "next.example.test:8443"
	const token = "synthetic_123"
	env := map[string]string{
		"SUB_HAPP_PROVIDER_ID": "id-1", "SUB_HAPP_NEW_HOST": active, "SUB_HAPP_FALLBACK_HOST": "other.example.test",
		"SUB_SNAPSHOT_URL": "https://127.0.0.1/snapshot", "SUB_TLS_CERT": "a", "SUB_TLS_KEY": "b", "SUB_TLS_CA": "ca",
	}
	cfg, err := settings.SubFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	h := subscriptionHTTP{prefix: "/profiles", migration: cfg.HappMigration}
	run := func(h subscriptionHTTP, method, ua, host, id, query string, slug *string) http.Header {
		r := httptest.NewRequest(method, "https://untrusted.example.test/injected", nil)
		r.URL.RawQuery = query
		r.Header.Set("User-Agent", ua)
		r.Header.Set("X-Forwarded-Host", "untrusted.example.test")
		header := make(http.Header)
		h.setHappMigration(header, r, host, id, slug)
		return header
	}
	const agent = "Happ/3.8.1 (iOS)"
	const query = "routing=ru-split&template=Case%20One&protocols=vless%2Ctrojan&lang=ru"
	got := run(h, "GET", agent, active, token, query, new("raw"))
	const path = "/profiles/synthetic_123/raw?lang=ru&protocols=vless%2Ctrojan&routing=ru-split&template=Case+One"
	if got.Get("new-url") != "https://"+active+path || got.Get("fallback-url") != "https://other.example.test"+path || got.Get("providerid") != "id-1" || got.Get("Cache-Control") != "private, no-store" {
		t.Fatal("incorrect migration headers")
	}
	deny := func(headers http.Header) {
		t.Helper()
		if len(headers) != 0 {
			t.Fatal("unexpected migration headers")
		}
	}
	deny(run(subscriptionHTTP{}, "GET", agent, active, token, "", nil))
	deny(run(h, "HEAD", agent, active, token, "", nil))
	deny(run(h, "GET", "not-Happ/1", active, token, "", nil))
	deny(run(h, "GET", agent, "untrusted.example.test", token, "", nil))
	deny(run(h, "GET", agent, "next.example.test", token, "", nil))
	deny(run(h, "GET", agent, active, "unsafe/../token", "", nil))
	deny(run(h, "GET", agent, active, token, "format=plain", new("raw")))
	for _, q := range []string{"x=1", "node=%0d%0afoo", "lang=ru&lang=en", "node=%XX", "node=%FF", "node=a;b", "fallback-url=foo"} {
		deny(run(h, "GET", agent, active, token, q, nil))
	}
}
