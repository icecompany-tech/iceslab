// Package settings parses the process environment into one value at start.
// A setting with no safe default is refused when absent, never guessed.
package settings

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Settings is what the api role needs, parsed.
type Settings struct {
	// Listen is the address the edge listens on.
	Listen string
	// DatabaseURL and RedisURL are the old backend's own stores (01-target.md,
	// rules 3 and 5).
	DatabaseURL string
	RedisURL    string
	// JWTSecret is the old backend's signing secret: a session is one session.
	JWTSecret []byte
	// TrustProxyHops counts the proxies in front of this process that add to
	// X-Forwarded-For (Bk-K13, Bk-K26). No default: the install sets it.
	TrustProxyHops int
	// CORSOrigins are compared whole with a request's Origin (config.ts, app.ts:264).
	CORSOrigins []string
	// AdminAllowedCountries empty means the geo gate is off.
	AdminAllowedCountries []string
	// HoneypotBanTTL is how long the trap bans an address.
	HoneypotBanTTL time.Duration
	// TelegramToken and TelegramChat empty mean no alerts.
	TelegramToken string
	TelegramChat  string
	// EdgeProbe turns on the service route the C0 gates are checked through.
	EdgeProbe bool
	// Snapshot is the listener `sub` pulls the subscription snapshot from. Off
	// unless all of it is set: C1 is written, not switched on, before B-2.
	Snapshot SnapshotListener
}

// SnapshotListener is the api's mTLS listener for `sub`.
type SnapshotListener struct {
	HWIDMaxDevices int
	Listen         string
	CertFile       string
	KeyFile        string
	// ClientCAFile is the CA whose certificates a `sub` shows.
	ClientCAFile string
	// Every is how often the snapshot is rebuilt to find a change (the seam
	// «Сигнал изменений» up to 60 s, 01-target.md).
	Every time.Duration
}

// On says whether the listener is set up.
func (s SnapshotListener) On() bool { return s.Listen != "" }

// Sub is what the role `sub` needs.
type Sub struct {
	// HappMigration is nil until all trusted migration settings are supplied.
	HappMigration               *HappMigration
	RequireProductAccess        bool
	JournalCapacity             int
	FetchJournalDir             string
	TrustProxyHops              int
	RateLimitIP, RateLimitToken int
	// PublicOrigin and PathPrefix build client links independently of request headers.
	PublicOrigin string
	PathPrefix   string
	// Listen is where `sub` answers; in slice 1 only its liveness and the
	// snapshot's age.
	Listen      string
	SnapshotURL string
	CertFile    string
	KeyFile     string
	// CAFile is the CA of the api's certificate.
	CAFile string
}

const (
	defaultSnapshotEvery = 30 * time.Second
	maxSnapshotEvery     = 60 * time.Second
)

// snapshotFromEnv reads API_SNAPSHOT_*: all or nothing.
func snapshotFromEnv(lookup func(string) (string, bool)) (SnapshotListener, error) {
	names := []string{"API_SNAPSHOT_LISTEN", "API_SNAPSHOT_TLS_CERT", "API_SNAPSHOT_TLS_KEY", "API_SNAPSHOT_CLIENT_CA"}
	values := make([]string, len(names))
	var set, unset []string
	for i, name := range names {
		v, _ := lookup(name)
		values[i] = strings.TrimSpace(v)
		if values[i] == "" {
			unset = append(unset, name)
		} else {
			set = append(set, name)
		}
	}
	if len(set) == 0 {
		return SnapshotListener{}, nil
	}
	if len(unset) > 0 {
		return SnapshotListener{}, fmt.Errorf("the snapshot listener needs all of its settings; set: %s, not set: %s",
			strings.Join(set, ", "), strings.Join(unset, ", "))
	}
	s := SnapshotListener{Listen: values[0], CertFile: values[1], KeyFile: values[2], ClientCAFile: values[3], Every: defaultSnapshotEvery}
	limit, err := hwidMaxDevices(lookup)
	if err != nil {
		return SnapshotListener{}, err
	}
	s.HWIDMaxDevices = limit
	if v, ok := lookup("API_SNAPSHOT_EVERY_SEC"); ok && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || time.Duration(n)*time.Second > maxSnapshotEvery {
			return SnapshotListener{}, fmt.Errorf("API_SNAPSHOT_EVERY_SEC must be from 1 to %d, got %q", int(maxSnapshotEvery.Seconds()), v)
		}
		s.Every = time.Duration(n) * time.Second
	}
	return s, nil
}

func hwidMaxDevices(lookup func(string) (string, bool)) (int, error) {
	v, _ := lookup("HWID_MAX_DEVICES_PER_USER")
	if v == "" {
		return 1000, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, errors.New("HWID_MAX_DEVICES_PER_USER must be positive")
	}
	return n, nil
}

// DefaultJournalCapacity is the process-local event budget used by sub.
const DefaultJournalCapacity = 10000

// SubFromEnv reads the role `sub`'s settings.
func SubFromEnv(lookup func(string) (string, bool)) (Sub, error) {
	var missing []string
	required := func(name string) string {
		v, ok := lookup(name)
		if !ok || strings.TrimSpace(v) == "" {
			missing = append(missing, name)
			return ""
		}
		return strings.TrimSpace(v)
	}
	origin, prefix, err := subscriptionAddress(lookup)
	if err != nil {
		return Sub{}, err
	}
	s := Sub{Listen: ":3100", PathPrefix: prefix, PublicOrigin: origin, RateLimitIP: 120, RateLimitToken: 30, JournalCapacity: DefaultJournalCapacity}
	if s.HappMigration, err = readHappMigration(lookup); err != nil {
		return Sub{}, err
	}
	if raw, ok := lookup("SUB_REQUIRE_PRODUCT_ACCESS"); ok {
		if raw != "true" && raw != "false" {
			return Sub{}, errors.New("SUB_REQUIRE_PRODUCT_ACCESS must be true or false")
		}
		s.RequireProductAccess = raw == "true"
	}
	if raw, ok := lookup("SUB_FETCH_JOURNAL_DIR"); ok {
		if !filepath.IsAbs(raw) || filepath.Clean(raw) != raw || filepath.Dir(raw) == raw || strings.TrimSpace(raw) != raw || strings.ContainsRune(raw, 0) {
			return Sub{}, errors.New("SUB_FETCH_JOURNAL_DIR requires an absolute private directory")
		}
		s.FetchJournalDir = raw
	}
	if raw, ok := lookup("SUB_JOURNAL_CAPACITY"); ok {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < 64 || n > 32768 {
			return Sub{}, errors.New("SUB_JOURNAL_CAPACITY must be between 64 and 32768 events")
		}
		s.JournalCapacity = n
	}
	for key, dest := range map[string]*int{"RATE_LIMIT_SUB_IP_PER_MIN": &s.RateLimitIP, "RATE_LIMIT_SUB_PER_MIN": &s.RateLimitToken} {
		if raw, ok := lookup(key); ok {
			n, e := strconv.Atoi(strings.TrimSpace(raw))
			if e != nil || n < 1 {
				return Sub{}, fmt.Errorf("%s must be a positive integer", key)
			}
			*dest = n
		}
	}
	if v, ok := lookup("SUB_TRUST_PROXY_HOPS"); ok {
		n, e := strconv.Atoi(v)
		if e != nil || n < 0 || n > maxHops {
			return Sub{}, fmt.Errorf("SUB_TRUST_PROXY_HOPS must be between 0 and %d", maxHops)
		}
		s.TrustProxyHops = n
	}
	if v, ok := lookup("SUB_LISTEN"); ok && v != "" {
		s.Listen = v
	}
	s.SnapshotURL = required("SUB_SNAPSHOT_URL")
	s.CertFile = required("SUB_TLS_CERT")
	s.KeyFile = required("SUB_TLS_KEY")
	s.CAFile = required("SUB_TLS_CA")
	if len(missing) > 0 {
		return Sub{}, fmt.Errorf("required and not set: %s", strings.Join(missing, ", "))
	}
	parsed, err := url.Parse(s.SnapshotURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return Sub{}, errors.New("SUB_SNAPSHOT_URL must be an https URL with a host: the link is mTLS")
	}
	return s, nil
}

func subscriptionAddress(lookup func(string) (string, bool)) (string, string, error) {
	prefix := "/sub"
	if v, ok := lookup("SUBSCRIPTION_PATH_PREFIX"); ok {
		if !subscriptionPrefix.MatchString(v) || v == "/api" || v == "/admin" || v == "/health" || v == "/assets" {
			return "", "", errors.New("invalid SUBSCRIPTION_PATH_PREFIX")
		}
		prefix = v
	}
	for _, key := range []string{"SUBSCRIPTION_PUBLIC_URL", "PUBLIC_URL"} {
		v, _ := lookup(key)
		if strings.TrimSpace(v) == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
			return "", "", fmt.Errorf("%s must be a public HTTP or HTTPS base URL", key)
		}
		return strings.TrimRight(u.String(), "/"), prefix, nil
	}
	return "", prefix, nil
}

var subscriptionPrefix = regexp.MustCompile(`^/[a-zA-Z0-9_-]+$`)

var countryCode = regexp.MustCompile(`^[A-Z]{2}$`)

const (
	defaultBanSeconds = 3600
	minBanSeconds     = 60
	minSecretLength   = 32
	maxHops           = 8
)

// FromEnv reads the settings through lookup, os.LookupEnv in production.
func FromEnv(lookup func(string) (string, bool)) (Settings, error) {
	var missing []string
	required := func(name string) string {
		v, ok := lookup(name)
		if !ok || strings.TrimSpace(v) == "" {
			missing = append(missing, name)
			return ""
		}
		return v
	}
	s := Settings{Listen: ":3000", HoneypotBanTTL: defaultBanSeconds * time.Second}
	if v, ok := lookup("API_LISTEN"); ok && v != "" {
		s.Listen = v
	}
	s.DatabaseURL = required("DATABASE_URL")
	s.RedisURL = required("REDIS_URL")
	secret := required("JWT_SECRET")
	hops := required("API_TRUST_PROXY_HOPS")
	if len(missing) > 0 {
		return Settings{}, fmt.Errorf("required and not set: %s", strings.Join(missing, ", "))
	}

	if len(secret) < minSecretLength {
		return Settings{}, fmt.Errorf("JWT_SECRET must be at least %d characters", minSecretLength)
	}
	s.JWTSecret = []byte(secret)

	n, err := strconv.Atoi(hops)
	if err != nil || n < 0 || n > maxHops {
		return Settings{}, fmt.Errorf("API_TRUST_PROXY_HOPS must be a number from 0 to %d, got %q", maxHops, hops)
	}
	s.TrustProxyHops = n

	// The old backend's default, for the same reason it has one.
	origins := "http://localhost:5173"
	if v, ok := lookup("CORS_ORIGIN"); ok {
		origins = v
	}
	for _, origin := range strings.Split(origins, ",") {
		s.CORSOrigins = append(s.CORSOrigins, strings.TrimSpace(origin))
	}
	if v, ok := lookup("ADMIN_ALLOWED_COUNTRIES"); ok {
		s.AdminAllowedCountries = parseCountries(v)
	}
	if v, ok := lookup("HONEYPOT_BLACKLIST_TTL_SEC"); ok && v != "" {
		ttl, err := strconv.Atoi(v)
		if err != nil || ttl < minBanSeconds {
			return Settings{}, fmt.Errorf("HONEYPOT_BLACKLIST_TTL_SEC must be at least %d, got %q", minBanSeconds, v)
		}
		s.HoneypotBanTTL = time.Duration(ttl) * time.Second
	}
	s.TelegramToken, _ = lookup("TELEGRAM_BOT_TOKEN")
	s.TelegramChat, _ = lookup("TELEGRAM_CHAT_ID")
	if v, ok := lookup("ICESLAB_EDGE_PROBE"); ok && v == "1" {
		s.EdgeProbe = true
	}
	if s.Snapshot, err = snapshotFromEnv(lookup); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// parseCountries keeps what the old backend keeps (config.ts:206): upper-cased
// two-letter codes, anything else dropped.
func parseCountries(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		code := strings.ToUpper(strings.TrimSpace(part))
		if countryCode.MatchString(code) {
			out = append(out, code)
		}
	}
	return out
}
