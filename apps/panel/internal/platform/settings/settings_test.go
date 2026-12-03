package settings_test

import (
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func env(over map[string]string) func(string) (string, bool) {
	base := map[string]string{
		"API_TS_BACKEND":       "http://iceslab-prod-backend:3000",
		"DATABASE_URL":         "postgres://x@db/x",
		"REDIS_URL":            "redis://redis:6379/0",
		"JWT_SECRET":           strings.Repeat("s", 32),
		"API_TRUST_PROXY_HOPS": "3",
	}
	for k, v := range over {
		if v == "<unset>" {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	return func(k string) (string, bool) { v, ok := base[k]; return v, ok }
}

func TestTheHopCountHasNoDefault(t *testing.T) {
	_, err := settings.FromEnv(env(map[string]string{"API_TRUST_PROXY_HOPS": "<unset>"}))
	if err == nil || !strings.Contains(err.Error(), "API_TRUST_PROXY_HOPS") {
		t.Fatalf("a missing hop count must stop the start and name itself, got %v", err)
	}
}

func TestEverythingMissingIsNamedAtOnce(t *testing.T) {
	_, err := settings.FromEnv(func(string) (string, bool) { return "", false })
	if err == nil {
		t.Fatal("started with nothing set")
	}
	for _, name := range []string{"API_TS_BACKEND", "DATABASE_URL", "REDIS_URL", "JWT_SECRET", "API_TRUST_PROXY_HOPS"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s not named in %q", name, err)
		}
	}
}

func TestRefusals(t *testing.T) {
	for name, over := range map[string]map[string]string{
		"hops not a number":  {"API_TRUST_PROXY_HOPS": "x"},
		"hops over 8":        {"API_TRUST_PROXY_HOPS": "9"},
		"hops negative":      {"API_TRUST_PROXY_HOPS": "-1"},
		"short secret":       {"JWT_SECRET": "short"},
		"backend no host":    {"API_TS_BACKEND": "backend:3000"},
		"ban under a minute": {"HONEYPOT_BLACKLIST_TTL_SEC": "59"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := settings.FromEnv(env(over)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestParsedValues(t *testing.T) {
	s, err := settings.FromEnv(env(map[string]string{
		"ADMIN_ALLOWED_COUNTRIES":    " ru, de ,xxx,1a",
		"HONEYPOT_BLACKLIST_TTL_SEC": "120",
		"ICESLAB_EDGE_PROBE":         "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.AdminAllowedCountries, ","); got != "RU,DE" {
		t.Errorf("countries = %q", got)
	}
	if s.HoneypotBanTTL != 2*time.Minute || s.TrustProxyHops != 3 || !s.EdgeProbe {
		t.Errorf("parsed = %+v", s)
	}
	if s.Listen != ":3000" {
		t.Errorf("listen = %q", s.Listen)
	}
}
