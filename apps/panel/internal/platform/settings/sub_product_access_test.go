package settings_test

import (
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func TestSubRequireProductAccess(t *testing.T) {
	const key = "SUB_REQUIRE_PRODUCT_ACCESS"
	env := map[string]string{"SUB_SNAPSHOT_URL": "https://api.fixture.test/snapshot", "SUB_TLS_CERT": "c", "SUB_TLS_KEY": "k", "SUB_TLS_CA": "ca"}
	read := func() (settings.Sub, error) {
		return settings.SubFromEnv(func(name string) (string, bool) { value, ok := env[name]; return value, ok })
	}
	cfg, err := read()
	if err != nil || cfg.RequireProductAccess {
		t.Fatalf("unset flag should preserve v1 support: %v", err)
	}
	for _, raw := range []string{"true", "false"} {
		env[key] = raw
		cfg, err = read()
		if err != nil || cfg.RequireProductAccess != (raw == "true") {
			t.Errorf("flag %q: got %t, err=%v", raw, cfg.RequireProductAccess, err)
		}
	}
	for _, raw := range []string{"", "0", "1", "TRUE", "False", "on", " true", "false ", "invalid-value"} {
		env[key] = raw
		if _, err = read(); err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "invalid-value") {
			t.Errorf("invalid %s %q did not yield a safe configuration error", key, raw)
		}
	}
}
