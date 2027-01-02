package settings_test

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"path/filepath"
	"testing"
)

func TestAWGPortLookupFromEnv(t *testing.T) {
	const prefix = "ICESLAB_AWG_PORT_LOOKUP_"
	const db = "ICESLAB_STAND_DATABASE_URL"
	dir := t.TempDir()
	fields := map[string]string{db: "postgres://127.0.0.1:5432/stand", prefix + "LISTEN": "127.0.0.1:8443", prefix + "CERT_FILE": filepath.Join(dir, "panel.pem"), prefix + "KEY_FILE": filepath.Join(dir, "panel.key"), prefix + "CLIENT_CA_FILE": filepath.Join(dir, "ca.pem")}
	check := func(want bool) {
		t.Helper()
		cfg, e := settings.AWGPortLookupFromEnv(env(fields))
		if want {
			if e != nil || cfg.DatabaseURL != fields[db] || cfg.Listen != fields[prefix+"LISTEN"] || cfg.CertFile != fields[prefix+"CERT_FILE"] || cfg.KeyFile != fields[prefix+"KEY_FILE"] || cfg.ClientCAFile != fields[prefix+"CLIENT_CA_FILE"] {
				t.Fatal("invalid settings result")
			}
		} else if e == nil || cfg != (settings.AWGPortLookup{}) {
			t.Fatal("unsafe settings accepted")
		}
	}
	check(true)
	for k, old := range fields {
		fields[k] = ""
		check(false)
		fields[k] = old
	}
	fields["DATABASE_URL"] = "postgres://localhost/stand"
	check(false)
	delete(fields, "DATABASE_URL")
	for _, addr := range []string{"0.0.0.0:8443", "localhost:8443", "127.0.0.1:0", "192.0.2.1:8443", "[::ffff:127.0.0.1]:8443", "127.0.0.1:08443", "[::1%lo]:8443"} {
		fields[prefix+"LISTEN"] = addr
		check(false)
	}
	fields[prefix+"LISTEN"] = "[::1]:8443"
	check(true)
	for _, key := range []string{"panel.key", fields[prefix+"CERT_FILE"], fields[prefix+"CLIENT_CA_FILE"], dir + "/../x", dir + "\x00"} {
		fields[prefix+"KEY_FILE"] = key
		check(false)
	}
	if _, e := settings.AWGPortLookupFromEnv(nil); e == nil {
		t.Fatal("missing settings source accepted")
	}
	if _, e := settings.AWGPortLookupFromEnv(env(awgOwnerTestEnv(t))); e == nil {
		t.Fatal("inherited owner settings")
	}
}
