// Package settings parses the process environment into one value at start.
// A setting with no safe default is refused when absent, never guessed.
package settings

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Settings is what the api role needs, parsed.
type Settings struct {
	// Listen is the address the edge listens on.
	Listen string
	// TSBackend is where everything not yet on Go goes.
	TSBackend *url.URL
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
}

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
	backend := required("API_TS_BACKEND")
	s.DatabaseURL = required("DATABASE_URL")
	s.RedisURL = required("REDIS_URL")
	secret := required("JWT_SECRET")
	hops := required("API_TRUST_PROXY_HOPS")
	if len(missing) > 0 {
		return Settings{}, fmt.Errorf("required and not set: %s", strings.Join(missing, ", "))
	}

	parsed, err := url.Parse(backend)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return Settings{}, errors.New("API_TS_BACKEND must be an http(s) URL with a host")
	}
	s.TSBackend = parsed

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
