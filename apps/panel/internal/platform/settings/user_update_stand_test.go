package settings_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func standEnv(over map[string]string) func(string) (string, bool) {
	values := map[string]string{
		"ICESLAB_STAND_DATABASE_URL": "postgres://worker@db:5432/stand",
		"ICESLAB_STAND_REDIS_URL":    "redis://cache:6379/4",
		"ICESLAB_STAND_JWT_SECRET":   strings.Repeat("j", 32),
	}
	for k, v := range over {
		values[k] = v
	}
	return env(values)
}

func TestUserUpdateStandSettings(t *testing.T) {
	lookup := standEnv(map[string]string{
		"API_LISTEN":              "0.0.0.0:3000",
		"CORS_ORIGIN":             "https://ordinary.example",
		"ADMIN_ALLOWED_COUNTRIES": "DE",
		"ICESLAB_EDGE_PROBE":      "1",
		"TELEGRAM_BOT_TOKEN":      "ordinary",
		"TELEGRAM_CHAT_ID":        "ordinary-chat",
		"API_SNAPSHOT_LISTEN":     "0.0.0.0:3443",
	})
	s, err := settings.UserUpdateStandFromEnv(lookup)
	if err != nil {
		t.Fatal(err)
	}
	if s.Listen != "127.0.0.1:3181" || s.DatabaseURL != "postgres://worker@db:5432/stand" ||
		s.RedisURL != "redis://cache:6379/4" || string(s.JWTSecret) != strings.Repeat("j", 32) {
		t.Fatal("the stand did not use its own listener and credentials")
	}
	if s.TSBackend != nil || s.TrustProxyHops != 0 || s.EdgeProbe || s.Snapshot.On() ||
		len(s.CORSOrigins) != 0 || len(s.AdminAllowedCountries) != 0 || s.TelegramToken != "" || s.TelegramChat != "" {
		t.Fatal("ordinary API configuration reached the stand")
	}

	lookup = standEnv(map[string]string{
		"ICESLAB_STAND_LISTEN":      "[::1]:3456",
		"ICESLAB_STAND_CORS_ORIGIN": "http://localhost:5173, http://127.0.0.1:5174",
	})
	s, err = settings.UserUpdateStandFromEnv(lookup)
	if err != nil {
		t.Fatal(err)
	}
	if s.Listen != "[::1]:3456" || !slices.Equal(s.CORSOrigins, []string{"http://localhost:5173", "http://127.0.0.1:5174"}) {
		t.Fatal("stand listener or origins were ignored")
	}
}

func TestUserUpdateStandRefusesAmbientOrUnsafeSettings(t *testing.T) {
	const sensitive = "SYNTHETIC_SETTING_MUST_STAY_PRIVATE"
	for _, tc := range []struct {
		name, setting, value string
	}{
		{"ordinary DB only", "DATABASE_URL", "<unset>"},
		{"ordinary Redis only", "REDIS_URL", "<unset>"},
		{"ordinary JWT only", "JWT_SECRET", "<unset>"},
		{"short JWT", "JWT_SECRET", "short"},
		{"wildcard bind", "LISTEN", ":9999"},
		{"public bind", "LISTEN", "192.0.2.1:9999"},
		{"unspecified IPv6 bind", "LISTEN", "[::]:9999"},
		{"bind requires IP", "LISTEN", "localhost:9999"},
		{"invalid bind port", "LISTEN", "127.0.0.1:65536"},
		{"postgres without a host", "DATABASE_URL", "postgres:///stand"},
		{"postgres without a database", "DATABASE_URL", "postgres://worker@pg/"},
		{"missing PG scheme", "DATABASE_URL", "dbname=stand"},
		{"db query overrides explicit database", "DATABASE_URL", "postgres://pg/stand?dbname=ordinary"},
		{"query overrides PG host", "DATABASE_URL", "postgres://pg/stand?host=ordinary"},
		{"service overrides PG target", "DATABASE_URL", "postgres://pg/stand?service=other"},
		{"private PG URI in parser error", "DATABASE_URL", "postgres://worker:" + sensitive + "@stand:%/db"},
		{"Redis without a host", "REDIS_URL", "redis:///4"},
		{"private Redis URI in parser error", "REDIS_URL", "redis://user:" + sensitive + "@stand/nan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "ICESLAB_STAND_" + tc.setting
			_, err := settings.UserUpdateStandFromEnv(standEnv(map[string]string{key: tc.value}))
			if err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), sensitive) {
				t.Fatal("expected a refusal naming only the bad setting")
			}
		})
	}
}

func TestUserUpdateStandRefusesTheOrdinaryDatabaseAndRedisTargets(t *testing.T) {
	shared := map[string]string{
		"DATABASE_URL": "postgresql://admin:ordinary@localhost/panel?sslmode=disable",
		"REDIS_URL":    "rediss://:ordinary@localhost:6379/2",
	}
	for _, tc := range []struct {
		key, target string
	}{
		{"ICESLAB_STAND_DATABASE_URL", "postgres://worker:stand@127.0.0.1:5432/panel"},
		{"ICESLAB_STAND_REDIS_URL", "redis://writer:stand@[::1]/0?db=2"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			shared[tc.key] = tc.target
			t.Cleanup(func() { delete(shared, tc.key) })
			if _, err := settings.UserUpdateStandFromEnv(standEnv(shared)); err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatal("a shared target was accepted")
			}
		})
	}
	shared["ICESLAB_STAND_DATABASE_URL"] = "postgres://worker@localhost/panel_copy"
	shared["ICESLAB_STAND_REDIS_URL"] = "redis://writer@localhost:6379/3"
	if _, err := settings.UserUpdateStandFromEnv(standEnv(shared)); err != nil {
		t.Fatalf("separate databases on the same host: %v", err)
	}
}

func TestStandStoresCompareNumericPorts(t *testing.T) {
	const secret = "private-stand-port-marker"
	pg := standEnv(map[string]string{
		"DATABASE_URL":               "postgres://admin@localhost:55448/ordinary",
		"ICESLAB_STAND_DATABASE_URL": "postgres://worker:" + secret + "@127.0.0.1:055448/ordinary",
	})
	for name, check := range map[string]func() error{
		"worker":   func() error { _, err := settings.UserUpdateStandDatabase(pg); return err },
		"listener": func() error { _, err := settings.UserUpdateStandFromEnv(pg); return err },
		"redis": func() error {
			_, err := settings.UserUpdateStandFromEnv(standEnv(map[string]string{
				"REDIS_URL":               "redis://localhost:06379/3",
				"ICESLAB_STAND_REDIS_URL": "redis://worker:" + secret + "@127.0.0.1:6379/3",
			}))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := check()
			if err == nil || !strings.Contains(err.Error(), "separate") || strings.Contains(err.Error(), secret) {
				t.Fatal("equivalent numeric port must cause a redacted shared-target refusal")
			}
		})
	}
}

func TestUserUpdateStandWorkerRequiresOnlyItsOwnDatabase(t *testing.T) {
	lookup := env(map[string]string{
		"ICESLAB_STAND_DATABASE_URL": "postgres://worker@127.0.0.1/stand?sslmode=disable",
	})
	got, err := settings.UserUpdateStandDatabase(lookup)
	if err != nil || got != "postgres://worker@127.0.0.1:5432/stand?sslmode=disable" {
		t.Fatal("worker failed to use the dedicated PostgreSQL target with a fixed port")
	}
	if _, err = settings.UserUpdateStandDatabase(env(nil)); err == nil {
		t.Fatal("worker inherited the ordinary DATABASE_URL")
	}
}

func TestStandSettingsCannotEnablePublicWriter(t *testing.T) {
	lookup := standEnv(map[string]string{"ICESLAB_STAND_LISTEN": "127.0.0.1:3456"})
	s, err := settings.FromEnv(lookup)
	if err != nil {
		t.Fatal(err)
	}
	if s.Listen != ":3000" || s.TSBackend == nil || s.DatabaseURL != "postgres://x@db/x" ||
		s.RedisURL != "redis://redis:6379/0" || string(s.JWTSecret) != strings.Repeat("s", 32) {
		t.Fatal("stand settings changed ordinary API configuration")
	}
}
