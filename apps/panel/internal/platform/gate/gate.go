// Package gate holds the edge's gates: the ban list, the trap and the country
// gate on every request, the rate limit on the routes served here (01-target.md,
// rule 6). Same order, same keys and same answers as the old backend's hook
// (lib/auth/security-gate.ts), so a ban set by either side holds on both.
package gate

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Answers the trap and the gates give, as the old backend gives them.
const (
	// TrapBody is the plausible 404 behind every trap path, static so a scanner
	// fingerprinting by length sees an ordinary miss (security-gate.ts:165-168).
	TrapBody = "<html><head><title>Not Found</title></head><body><h1>Not Found</h1><p>The requested URL was not found on this server.</p></body></html>"

	// negativeCacheTTL: a ban set by the other side is seen within this
	// (security-gate.ts:87), and it is what the checks of a ban have to wait out.
	negativeCacheTTL = 5 * time.Second
	cacheCapacity    = 10000

	// LimitPerMinute is the old backend's global budget (app.ts:273-276).
	LimitPerMinute = 100
	// OperatorReadsPerMinute is shared by all tabs of one signed-in operator.
	OperatorReadsPerMinute = 300
	limitWindow            = time.Minute
)

// IsTrap says whether a request URL is one of the paths nothing here serves and
// scanners try (security-gate.ts:39-48), case blind and without its query.
func IsTrap(requestURI string) bool {
	path, _, _ := strings.Cut(requestURI, "?")
	path = strings.ToLower(path)
	switch path {
	case "/.env", "/.git/config", "/.aws/credentials", "/wp-config.php", "/xmlrpc.php", "/phpinfo.php", "/server-status":
		return true
	}
	for _, prefix := range []string{"/wp-admin", "/wp-login", "/wordpress", "/phpmyadmin", "/.git/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

var countryCode = regexp.MustCompile(`^[A-Z]{2}$`)

// CountryAllowed is the country gate (security-gate.ts:181-193). Only `/api/`
// routes are gated, public paths never are, an empty list turns it off and a
// missing or malformed country on a gated path is a refusal. The raw request URI
// is what is matched: Bk-52 changes that after the switch, not before (rule 10).
func CountryAllowed(allowed []string, requestURI string, country string, hasCountry bool) bool {
	if len(allowed) == 0 || isPublicPath(requestURI) || !strings.HasPrefix(requestURI, "/api/") {
		return true
	}
	if !hasCountry {
		return false
	}
	c := strings.ToUpper(country)
	if !countryCode.MatchString(c) {
		return false
	}
	for _, a := range allowed {
		if a == c {
			return true
		}
	}
	return false
}

func isPublicPath(requestURI string) bool {
	if requestURI == "/api/auth/status" {
		return true
	}
	for _, p := range []string{"/sub/", "/api/internal/", "/health", "/healthz"} {
		if strings.HasPrefix(requestURI, p) {
			return true
		}
	}
	return false
}

// banCache sits over the ban lookup so a polling client does not cost a Redis
// call on every request (security-gate.ts:79-115): positives for the ban's length,
// negatives briefly. Oldest entry out at capacity, so a flood of addresses cannot
// grow it.
type banCache struct {
	mu     sync.Mutex
	now    func() time.Time
	posTTL time.Duration
	byIP   map[string]banEntry
	order  []string
}

type banEntry struct {
	banned  bool
	expires time.Time
}

func newBanCache(now func() time.Time, posTTL time.Duration) *banCache {
	return &banCache{now: now, posTTL: posTTL, byIP: make(map[string]banEntry)}
}

func (c *banCache) get(ip string) (banned, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byIP[ip]
	if !ok {
		return false, false
	}
	if c.now().After(e.expires) {
		delete(c.byIP, ip)
		c.dropFromOrder(ip)
		return false, false
	}
	return e.banned, true
}

func (c *banCache) set(ip string, banned bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ttl := negativeCacheTTL
	if banned {
		ttl = c.posTTL
	}
	if _, ok := c.byIP[ip]; !ok {
		if len(c.order) >= cacheCapacity {
			delete(c.byIP, c.order[0])
			c.order = c.order[1:]
		}
		c.order = append(c.order, ip)
	}
	c.byIP[ip] = banEntry{banned: banned, expires: c.now().Add(ttl)}
}

func (c *banCache) dropFromOrder(ip string) {
	for i, v := range c.order {
		if v == ip {
			c.order = append(c.order[:i], c.order[i+1:]...)
			return
		}
	}
}

// BanKey is the Redis key of a ban, the old backend's (security-gate.ts:77).
func BanKey(ip string) string {
	return "sec:blacklist:" + ip
}

// LimitKey is the Redis key of the global budget (@fastify/rate-limit 10.3.0,
// store/RedisStore.js:34 and index.js:29).
func LimitKey(ip string) string {
	return "fastify-rate-limit-" + ip
}

// EscapeMarkdown escapes what Telegram's Markdown treats as markup
// (lib/notify/telegram-notify.ts:65-67).
func EscapeMarkdown(s string) string {
	return strings.NewReplacer("_", `\_`, "*", `\*`, "`", "\\`", "[", `\[`, "]", `\]`).Replace(s)
}

// TrapAlert is the first-hit message (security-gate.ts:157-159). Temporary here:
// what to send is the Alerts context's (03-domain.md, section 3), which takes this
// text in C2; until then TestTheTrapAlertKeepsTheOldText holds it word for word.
func TrapAlert(ip, url string, ban time.Duration) string {
	return fmt.Sprintf("🪤 *Honeypot triggered*\nip: `%s`\npath: `%s`\nblacklisted for %ds",
		EscapeMarkdown(ip), EscapeMarkdown(url), int(ban.Seconds()))
}

// LimitVerdict is one count against the budget.
type LimitVerdict struct {
	Allowed      bool
	Remaining    int
	ResetSeconds int
	TTL          time.Duration
}

func routeVerdict(current int64, ttl time.Duration, limit int) LimitVerdict {
	remaining := limit - int(current)
	if remaining < 0 {
		remaining = 0
	}
	return LimitVerdict{
		Allowed:      current <= int64(limit),
		Remaining:    remaining,
		ResetSeconds: int(math.Ceil(ttl.Seconds())),
		TTL:          ttl,
	}
}

// RetryIn words a wait as the plugin's message does (@lukeed/ms format, long).
func RetryIn(ttl time.Duration) string {
	ms := float64(ttl.Milliseconds())
	const (
		sec  = 1000.0
		min  = sec * 60
		hour = min * 60
	)
	word := func(value float64, unit string) string {
		n := int(math.Floor(value + 0.5))
		if n != 1 {
			unit += "s"
		}
		return fmt.Sprintf("%d %s", n, unit)
	}
	switch {
	case ms < sec:
		return fmt.Sprintf("%d ms", int(ms))
	case ms < min:
		return word(ms/sec, "second")
	case ms < hour:
		return word(ms/min, "minute")
	default:
		return word(ms/hour, "hour")
	}
}
