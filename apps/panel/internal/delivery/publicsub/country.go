package publicsub

import (
	"container/list"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

const (
	countryCacheTTL      = time.Minute
	countryCacheCapacity = 10_000
)

type countryEntry struct {
	ip      netip.Addr
	country string
	expires time.Time
}

// CountryCache resolves and caches the country's trusted edge signal in memory.
// An empty country is also cached, as in the original subscription route.
type CountryCache struct {
	clock   kernel.Clock
	mu      sync.Mutex
	byIP    map[netip.Addr]string
	entries list.List
}

func NewCountryCache(clock kernel.Clock) *CountryCache {
	return &CountryCache{clock: clock, byIP: make(map[netip.Addr]string)}
}

// Lookup uses the verified client address and an already trusted country hint.
// It does not inspect request headers or attempt any network or disk lookup.
func (c *CountryCache) Lookup(ip netip.Addr, trustedHint string) string {
	if !ip.IsValid() || ip.Zone() != "" {
		return ""
	}
	ip = ip.Unmap()
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now()
	for e := c.entries.Front(); e != nil && !e.Value.(countryEntry).expires.After(now); e = c.entries.Front() {
		c.evict(e)
	}
	if country, ok := c.byIP[ip]; ok {
		return country
	}
	country := normalizedCountry(trustedHint)
	if len(c.byIP) >= countryCacheCapacity {
		c.evict(c.entries.Front())
	}
	c.byIP[ip] = country
	c.entries.PushBack(countryEntry{ip: ip, country: country, expires: now.Add(countryCacheTTL)})
	return country
}

func (c *CountryCache) evict(e *list.Element) {
	delete(c.byIP, e.Value.(countryEntry).ip)
	c.entries.Remove(e)
}

func normalizedCountry(hint string) string {
	country := strings.ToUpper(trimJS(hint))
	if len(country) != 2 || country == "XX" ||
		country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z' {
		return ""
	}
	return country
}
