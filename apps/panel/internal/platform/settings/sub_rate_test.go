package settings_test

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func TestSubFromEnvRateAndProxyDefaults(t *testing.T) {
	base := map[string]string{"SUBSCRIPTION_PUBLIC_URL": "https://sub.fixture.test", "SUB_SNAPSHOT_URL": "https://api.fixture.test/snapshot", "SUB_TLS_CERT": "cert", "SUB_TLS_KEY": "key", "SUB_TLS_CA": "ca"}
	lookup := func(extra map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) {
			v, ok := base[k]
			if !ok {
				v, ok = extra[k]
			}
			return v, ok
		}
	}
	got, err := settings.SubFromEnv(lookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got.RateLimitIP != 120 || got.RateLimitToken != 30 || got.TrustProxyHops != 0 || got.JournalCapacity != 10000 {
		t.Fatalf("defaults: %+v", got)
	}
	got, err = settings.SubFromEnv(lookup(map[string]string{"RATE_LIMIT_SUB_IP_PER_MIN": "7", "RATE_LIMIT_SUB_PER_MIN": "3", "SUB_TRUST_PROXY_HOPS": "8"}))
	if err != nil {
		t.Fatal(err)
	}
	if got.RateLimitIP != 7 || got.RateLimitToken != 3 || got.TrustProxyHops != 8 {
		t.Fatalf("overrides: %+v", got)
	}
	for _, raw := range []string{"9", "-1", "invalid"} {
		if _, err := settings.SubFromEnv(lookup(map[string]string{"SUB_TRUST_PROXY_HOPS": raw})); err == nil {
			t.Fatalf("accepted hops=%q", raw)
		}
	}
	for _, raw := range []string{"", "-1", "0", "63", "32769", "invalid"} {
		if _, err := settings.SubFromEnv(lookup(map[string]string{"SUB_JOURNAL_CAPACITY": raw})); err == nil {
			t.Fatalf("accepted journal capacity %q", raw)
		}
	}
	for raw, want := range map[string]int{"64": 64, " 24000 ": 24000, "32768": 32768} {
		cfg, err := settings.SubFromEnv(lookup(map[string]string{"SUB_JOURNAL_CAPACITY": raw}))
		if err != nil || cfg.JournalCapacity != want {
			t.Fatalf("journal capacity %q: got %d, err %v", raw, cfg.JournalCapacity, err)
		}
	}
	if got.FetchJournalDir != "" {
		t.Fatal("unexpected on-disk journal")
	}
	for _, path := range []string{"", "relative", "/", "/tmp/../bad", "/tmp/ ", "./journal"} {
		if _, err := settings.SubFromEnv(lookup(map[string]string{"SUB_FETCH_JOURNAL_DIR": path})); err == nil {
			t.Fatal("unsafe history path")
		}
	}
	dir := t.TempDir()
	if cfg, err := settings.SubFromEnv(lookup(map[string]string{"SUB_FETCH_JOURNAL_DIR": dir})); err != nil || cfg.FetchJournalDir != dir {
		t.Fatal("valid history path")
	}
	for _, explicitHops := range []string{"0", "1"} {
		cfg, err := settings.SubFromEnv(lookup(map[string]string{"SUB_TRUST_PROXY_HOPS": explicitHops}))
		if err != nil || cfg.TrustProxyHops != int(explicitHops[0]-'0') {
			t.Fatalf("explicit hop %s failed", explicitHops)
		}
	}
	for _, key := range []string{"RATE_LIMIT_SUB_IP_PER_MIN", "RATE_LIMIT_SUB_PER_MIN"} {
		for _, value := range []string{"0", "-1", "invalid"} {
			if _, err := settings.SubFromEnv(lookup(map[string]string{key: value})); err == nil {
				t.Fatalf("accepted %s=%q", key, value)
			}
		}
	}
}
