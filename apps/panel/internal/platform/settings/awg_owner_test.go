package settings_test

import (
	"net/netip"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

const awgEnv = "ICESLAB_AWG_OWNER_"

func awgOwnerTestEnv(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	return map[string]string{
		"ICESLAB_STAND_DATABASE_URL": "postgres://worker@db/stand",
		awgEnv + "LISTEN":            "127.0.0.2:3445",
		awgEnv + "CERT_FILE":         filepath.Join(dir, "server.crt"),
		awgEnv + "KEY_FILE":          filepath.Join(dir, "server.key"),
		awgEnv + "CLIENT_CA_FILE":    filepath.Join(dir, "client-ca.crt"),
		awgEnv + "CLIENT_SHA256":     "12" + strings.Repeat("ab", 31),
		awgEnv + "NODE_ID":           "a0000001-0000-4000-8000-000000000011",
		awgEnv + "PROFILE_ID":        "a0000001-0000-4000-8000-000000000012",
		awgEnv + "BINDING_ID":        "a0000001-0000-4000-8000-000000000013",
		awgEnv + "HOST":              "192.0.2.45",
		awgEnv + "GENERATION":        "1",
	}
}

func TestAWGOwnerFromEnv(t *testing.T) {
	values := awgOwnerTestEnv(t)
	for _, v := range []string{"", "0", "true", "1 ", "1"} {
		values[awgEnv+"REQUIRE_LEASE"] = v
		got, err := settings.AWGOwnerFromEnv(env(values))
		if (err == nil) != (v == "1") || got.RequireLease != (v == "1") {
			t.Fatal("invalid explicit lease policy")
		}
	}
	for _, tc := range []struct {
		name, listen, generation string
		three                    bool
	}{
		{"IPv4 generation 1", "127.0.0.2:3445", "1", false},
		{"IPv6 generation 3", "[::1]:65535", "3", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := awgOwnerTestEnv(t)
			values[awgEnv+"LISTEN"], values[awgEnv+"GENERATION"] = tc.listen, tc.generation
			got, err := settings.AWGOwnerFromEnv(env(values))
			if err != nil {
				t.Fatal(err)
			}
			wantPin := [32]byte{0x12}
			for i := 1; i < len(wantPin); i++ {
				wantPin[i] = 0xab
			}
			want := settings.AWGOwner{
				DatabaseURL: "postgres://worker@db:5432/stand", Listen: tc.listen,
				CertFile: values[awgEnv+"CERT_FILE"], KeyFile: values[awgEnv+"KEY_FILE"], ClientCAFile: values[awgEnv+"CLIENT_CA_FILE"],
				ClientSHA256: wantPin, NodeID: uuid.MustParse(values[awgEnv+"NODE_ID"]),
				ProfileID: uuid.MustParse(values[awgEnv+"PROFILE_ID"]), BindingID: uuid.MustParse(values[awgEnv+"BINDING_ID"]),
				Host: netip.MustParseAddr("192.0.2.45"), Generation3: tc.three,
			}
			if got != want {
				t.Fatal("AWG owner settings differ from the explicit input")
			}
		})
	}
}

func TestAWGOwnerFromEnvRequiresEverySetting(t *testing.T) {
	values := awgOwnerTestEnv(t)
	for key, value := range values {
		t.Run(key, func(t *testing.T) {
			delete(values, key)
			defer func() { values[key] = value }()
			got, err := settings.AWGOwnerFromEnv(env(values))
			if err == nil || !strings.Contains(err.Error(), key) || got != (settings.AWGOwner{}) {
				t.Fatal("missing setting must be rejected without partial configuration")
			}
		})
	}
	if _, err := settings.AWGOwnerFromEnv(nil); err == nil {
		t.Fatal("nil environment reader accepted")
	}
}

func TestAWGOwnerFromEnvRejectsInvalidSettings(t *testing.T) {
	const secret = "SYNTHETIC_SETTING_MUST_STAY_PRIVATE"
	for _, tc := range []struct {
		key, value string
	}{
		{"LISTEN", "localhost:3445"},
		{"LISTEN", "0.0.0.0:3445"},
		{"LISTEN", "192.0.2.45:3445"},
		{"LISTEN", "127.0.0.1:0"},
		{"LISTEN", "127.0.0.1:03445"},
		{"LISTEN", "127.0.0.1:65536"},
		{"LISTEN", "[0:0:0:0:0:0:0:1]:3445"},
		{"LISTEN", "[::1%lo]:3445"},
		{"LISTEN", "[::ffff:127.0.0.1]:3445"},
		{"LISTEN", " 127.0.0.1:3445"},
		{"CERT_FILE", secret + ".crt"},
		{"CLIENT_SHA256", strings.Repeat("0", 64)},
		{"CLIENT_SHA256", strings.Repeat("a", 63)},
		{"CLIENT_SHA256", strings.Repeat("A", 64)},
		{"CLIENT_SHA256", strings.Repeat("g", 64)},
		{"CLIENT_SHA256", secret},
		{"NODE_ID", uuid.Nil.String()},
		{"PROFILE_ID", "A0000001-0000-4000-8000-000000000012"},
		{"BINDING_ID", "a0000001000040008000000000000013"},
		{"HOST", "192.0.2.045"},
		{"HOST", "0.0.0.0"},
		{"HOST", "224.0.0.1"},
		{"HOST", "255.255.255.255"},
		{"HOST", "::ffff:192.0.2.45"},
		{"HOST", "::1"},
		{"HOST", "192.0.2.45:443"},
		{"GENERATION", "0"},
		{"GENERATION", "2"},
		{"GENERATION", "03"},
		{"GENERATION", "3.1"},
		{"GENERATION", " 3"},
	} {
		values := awgOwnerTestEnv(t)
		key := awgEnv + tc.key
		values[key] = tc.value
		assertAWGOwnerEnvError(t, values, key, secret)
	}
	for _, key := range []string{"KEY_FILE", "CLIENT_CA_FILE"} {
		values := awgOwnerTestEnv(t)
		cert := values[awgEnv+"CERT_FILE"]
		values[awgEnv+key] = filepath.Dir(cert) + string(filepath.Separator) + ".." + string(filepath.Separator) + secret
		assertAWGOwnerEnvError(t, values, awgEnv+key, secret)
		values[awgEnv+key] = cert
		assertAWGOwnerEnvError(t, values, awgEnv+key, cert)
	}
	if runtime.GOOS == "windows" {
		values := awgOwnerTestEnv(t)
		cert := values[awgEnv+"CERT_FILE"]
		values[awgEnv+"KEY_FILE"] = filepath.Join(filepath.Dir(cert), "SERVER.CRT")
		assertAWGOwnerEnvError(t, values, awgEnv+"KEY_FILE", cert)
	}
	for _, pair := range [][2]string{{"NODE_ID", "PROFILE_ID"}, {"NODE_ID", "BINDING_ID"}, {"PROFILE_ID", "BINDING_ID"}} {
		values := awgOwnerTestEnv(t)
		values[awgEnv+pair[1]] = values[awgEnv+pair[0]]
		assertAWGOwnerEnvError(t, values, awgEnv+pair[1], values[awgEnv+pair[0]])
	}
}

func TestAWGOwnerFromEnvUsesStandDatabaseGuard(t *testing.T) {
	const private = "syntheticDBPassword"
	for _, dsn := range []string{"postgres://worker:" + private + "@db:%/stand", "postgres://worker:" + private + "@localhost/panel"} {
		values := awgOwnerTestEnv(t)
		values["ICESLAB_STAND_DATABASE_URL"] = dsn
		values["DATABASE_URL"] = "postgres://admin@127.0.0.1:5432/panel"
		assertAWGOwnerEnvError(t, values, "ICESLAB_STAND_DATABASE_URL", private)
	}
	values := awgOwnerTestEnv(t)
	values["DATABASE_URL"] = values["ICESLAB_STAND_DATABASE_URL"]
	values[awgEnv+"DATABASE_URL"] = values["ICESLAB_STAND_DATABASE_URL"]
	delete(values, "ICESLAB_STAND_DATABASE_URL")
	assertAWGOwnerEnvError(t, values, "ICESLAB_STAND_DATABASE_URL", values["DATABASE_URL"])
}

func assertAWGOwnerEnvError(t *testing.T, values map[string]string, key, private string) {
	t.Helper()
	got, err := settings.AWGOwnerFromEnv(env(values))
	if err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), private) || got != (settings.AWGOwner{}) {
		t.Fatalf("expected rejection naming %s without a value or partial configuration", key)
	}
}
