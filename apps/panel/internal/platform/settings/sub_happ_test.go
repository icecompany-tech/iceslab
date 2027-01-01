package settings_test

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"strings"
	"testing"
)

func TestHappMigrationSettings(t *testing.T) {
	env := map[string]string{"SUB_SNAPSHOT_URL": "https://api.example.test/snapshot", "SUB_TLS_CERT": "c", "SUB_TLS_KEY": "k", "SUB_TLS_CA": "ca"}
	read := func() (settings.Sub, error) {
		return settings.SubFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	}
	cfg, err := read()
	if err != nil || cfg.HappMigration != nil {
		t.Fatal("unexpected migration by default")
	}
	const provider = "SUB_HAPP_PROVIDER_ID"
	const primary = "SUB_HAPP_NEW_HOST"
	const backup = "SUB_HAPP_FALLBACK_HOST"
	env[provider] = "fixture-123"
	env[primary] = "next.example.test:8443"
	env[backup] = "spare.example.test"
	cfg, err = read()
	if err != nil || cfg.HappMigration == nil {
		t.Fatal("missing explicit migration", err)
	}
	for _, key := range []string{provider, primary, backup} {
		saved := env[key]
		delete(env, key)
		if _, err = read(); err == nil {
			t.Errorf("accepted missing %s", key)
		}
		for _, bad := range []string{"", " ", "invalid\r\nInjected: value", "user@domain.example", "invalid/path", "invalid?query", "invalid#fragment", strings.Repeat("a", 254)} {
			env[key] = bad
			if _, err = read(); err == nil || strings.Contains(err.Error(), "fixture-123") {
				t.Errorf("unsafe %s", key)
			}
		}
		env[key] = saved
	}
	for _, bad := range []string{"NEXT.example.test", "spare.example.test:443", "spare.example.test:8000", "localhost", "127.0.0.1", "127.1", "0x7f.0x1", "https://other.example.test", "host..example", "-host.example", "host.example:0", "host.example:65536", "host.example:0443", "host.example."} {
		env[primary] = bad
		if _, err = read(); err == nil {
			t.Errorf("unsafe migration destination %q", bad)
		}
	}
}
