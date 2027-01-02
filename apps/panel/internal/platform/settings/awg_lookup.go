package settings

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"runtime"
	"strings"
)

// AWGPortLookup configures a separate stand process. Each exit's leaf
// fingerprint is checked against its node and generation in PostgreSQL.
type AWGPortLookup struct {
	DatabaseURL, Listen, CertFile, KeyFile, ClientCAFile string
}

func AWGPortLookupFromEnv(lookup func(string) (string, bool)) (AWGPortLookup, error) {
	if lookup == nil {
		return AWGPortLookup{}, fmt.Errorf("AWG lookup environment is required")
	}
	db, err := UserUpdateStandDatabase(lookup)
	if err != nil {
		return AWGPortLookup{}, err
	}
	const prefix = "ICESLAB_AWG_PORT_LOOKUP_"
	cfg, err := readPrivateAWG(func(k string) string {
		v, ok := lookup(prefix + k)
		if !ok {
			return ""
		}
		return v
	}, func(key, detail string) error { return fmt.Errorf("%s%s %s", prefix, key, detail) })
	if err != nil {
		return AWGPortLookup{}, err
	}
	cfg.DatabaseURL = db
	return cfg, nil
}

func readPrivateAWG(get func(string) string, settingError func(string, string) error) (AWGPortLookup, error) {
	cfg := AWGPortLookup{Listen: get("LISTEN")}
	addr, err := netip.ParseAddrPort(cfg.Listen)
	if err != nil || addr.String() != cfg.Listen || addr.Port() == 0 ||
		!addr.Addr().IsLoopback() || addr.Addr().Zone() != "" || addr.Addr().Is4In6() {
		return AWGPortLookup{}, settingError("LISTEN", "must be a canonical loopback IP and nonzero port")
	}

	paths := []struct {
		key string
		dst *string
	}{
		{"CERT_FILE", &cfg.CertFile},
		{"KEY_FILE", &cfg.KeyFile},
		{"CLIENT_CA_FILE", &cfg.ClientCAFile},
	}
	for i, path := range paths {
		value := get(path.key)
		if !filepath.IsAbs(value) || filepath.Clean(value) != value || strings.ContainsRune(value, 0) {
			return AWGPortLookup{}, settingError(path.key, "must be an absolute clean path")
		}
		for _, prior := range paths[:i] {
			if value == *prior.dst || (runtime.GOOS == "windows" && strings.EqualFold(value, *prior.dst)) {
				return AWGPortLookup{}, settingError(path.key, "must be distinct from the other TLS paths")
			}
		}
		*path.dst = value
	}
	return cfg, nil
}
