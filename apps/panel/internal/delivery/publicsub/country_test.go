package publicsub

import (
	"net/netip"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type countryClock struct{ at time.Time }

func (c *countryClock) Now() time.Time { return c.at }

func TestCountryCacheKeepsPositiveAndNegativeResultsForOneMinute(t *testing.T) {
	clock := &countryClock{at: time.Unix(123, 0)}
	cache := NewCountryCache(clock)
	positive := netip.MustParseAddr("192.0.2.1")
	negative := netip.MustParseAddr("2001:db8::2")
	if cache.Lookup(netip.Addr{}, "NL") != "" || cache.Lookup(positive, "  nl ") != "NL" ||
		cache.Lookup(negative, "XX") != "" {
		t.Fatal("invalid or normalized country did not match the upstream contract")
	}
	clock.at = clock.at.Add(time.Minute - time.Nanosecond)
	if cache.Lookup(netip.MustParseAddr("::ffff:192.0.2.1"), "") != "NL" || cache.Lookup(negative, "RU") != "" {
		t.Fatal("cached positive or negative result was refreshed early")
	}
	clock.at = clock.at.Add(time.Nanosecond)
	if cache.Lookup(positive, "DE") != "DE" || cache.Lookup(negative, "RU") != "RU" {
		t.Fatal("stale country survived a full minute")
	}
	for _, hint := range []string{"_", "", "A1", "T1", "DE,NL", "日本"} {
		if normalizedCountry(hint) != "" {
			t.Fatal("malformed country accepted")
		}
	}
}

func TestCountryCacheEvictsTheOldestIPAtCapacity(t *testing.T) {
	cache := NewCountryCache(kernel.FixedClock(time.Unix(123, 0)))
	oldest := netip.AddrFrom4([4]byte{192, 0, 2, 1})
	cache.Lookup(oldest, "RU")
	for n := range countryCacheCapacity {
		ip := netip.AddrFrom4([4]byte{198, 51, byte(n >> 8), byte(n)})
		cache.Lookup(ip, "")
	}
	if len(cache.byIP) != countryCacheCapacity || cache.entries.Len() != countryCacheCapacity || cache.Lookup(oldest, "DE") != "DE" {
		t.Fatal("cache exceeded its bound or retained the oldest entry")
	}
}
