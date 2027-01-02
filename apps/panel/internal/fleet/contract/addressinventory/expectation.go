package addressinventory

import (
	"net/netip"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
)

// ValidExpectationIP accepts an explicit clear or one canonical unicast public address.
func ValidExpectationIP(raw string) bool {
	if raw == "" {
		return true
	}
	ip, err := netip.ParseAddr(raw)
	if err != nil || ip.Is4In6() || ip.Zone() != "" || ip.String() != raw || !ip.IsGlobalUnicast() || !clientip.IsPublicRoutable(raw) {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, reserved := range []string{
		"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"2001::/23", "2002::/16", "3fff::/20",
	} {
		if netip.MustParsePrefix(reserved).Contains(ip) {
			return false
		}
	}
	return true
}
