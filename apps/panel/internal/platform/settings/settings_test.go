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

func TestTheSnapshotListenerIsAllOrNothing(t *testing.T) {
	base := map[string]string{
		"API_TS_BACKEND": "http://backend:3000", "DATABASE_URL": "postgres://x", "REDIS_URL": "redis://x",
		"JWT_SECRET": "0123456789012345678901234567890123456789", "API_TRUST_PROXY_HOPS": "1",
	}
	lookup := func(extra map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) {
			if v, ok := extra[k]; ok {
				return v, true
			}
			v, ok := base[k]
			return v, ok
		}
	}
	s, err := settings.FromEnv(lookup(nil))
	if err != nil || s.Snapshot.On() {
		t.Fatalf("off by default: %+v %v", s.Snapshot, err)
	}
	full := map[string]string{"API_SNAPSHOT_LISTEN": ":3443", "API_SNAPSHOT_TLS_CERT": "c", "API_SNAPSHOT_TLS_KEY": "k", "API_SNAPSHOT_CLIENT_CA": "ca"}
	s, err = settings.FromEnv(lookup(full))
	if err != nil || !s.Snapshot.On() || s.Snapshot.Every.Seconds() != 30 {
		t.Fatalf("%+v %v", s.Snapshot, err)
	}
	half := map[string]string{"API_SNAPSHOT_LISTEN": ":3443", "API_SNAPSHOT_TLS_CERT": "c"}
	if _, err := settings.FromEnv(lookup(half)); err == nil {
		t.Fatal("half a listener started")
	}
	for _, every := range []string{"0", "61", "x"} {
		full["API_SNAPSHOT_EVERY_SEC"] = every
		if _, err := settings.FromEnv(lookup(full)); err == nil {
			t.Errorf("every %q taken", every)
		}
	}
}

func TestSubNeedsAnHTTPSURLAndItsPair(t *testing.T) {
	env := map[string]string{"SUB_SNAPSHOT_URL": "https://api:3443/snapshot", "SUB_TLS_CERT": "c", "SUB_TLS_KEY": "k", "SUB_TLS_CA": "ca"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	s, err := settings.SubFromEnv(lookup)
	if err != nil || s.Listen != ":3100" || s.SnapshotURL != env["SUB_SNAPSHOT_URL"] {
		t.Fatalf("%+v %v", s, err)
	}
	env["SUB_SNAPSHOT_URL"] = "http://api:3443/snapshot"
	if _, err := settings.SubFromEnv(lookup); err == nil {
		t.Fatal("plain http taken for an mTLS link")
	}
	delete(env, "SUB_TLS_KEY")
	if _, err := settings.SubFromEnv(lookup); err == nil {
		t.Fatal("no key and started")
	}
}
