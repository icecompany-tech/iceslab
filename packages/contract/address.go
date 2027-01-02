package contract

import (
	"net/netip"
	"strings"
)

// AddressInventoryPath returns the agent's last complete snapshot without triggering probes.
const AddressInventoryPath = "/v1/address-inventory"

// AddressSnapshot is a full replacement within a node process generation.
// Revision is a decimal string so JavaScript clients never round the counter.
type AddressSnapshot struct {
	Schema     int                  `json:"schema"`
	NodeID     string               `json:"nodeId"`
	Generation string               `json:"generation"`
	Revision   string               `json:"revision"`
	ObservedAt string               `json:"observedAt"`
	Addresses  []AddressObservation `json:"addresses"`
	Routes     []AddressRoute       `json:"routes"`
}

// AddressObservation binds measurements to one local source on one interface.
type AddressObservation struct {
	ID           string         `json:"id"`
	Interface    string         `json:"interface"`
	LocalIP      string         `json:"localIp"`
	PrefixLength int            `json:"prefixLength"`
	Up           bool           `json:"up"`
	Kind         string         `json:"kind"`
	Observations []AddressProbe `json:"observations"`
}

// AddressProbe identifies a configured observer without exposing its URL.
type AddressProbe struct {
	Observer string `json:"observer"`
	PublicIP string `json:"publicIp"`
	Status   string `json:"status"`
}

// AddressRoute describes a route observed in the OS. It is never an instruction.
type AddressRoute struct {
	Interface   string `json:"interface"`
	Destination string `json:"destination"`
	Gateway     string `json:"gateway"`
	Table       string `json:"table"`
}

// AddressAssessment is diagnostic evidence only. The caller owns snapshot
// freshness, resource uniqueness across sources and any admission decision.
type AddressAssessment struct {
	PublicIP string `json:"publicIp"`
	State    string `json:"state"`
	Reason   string `json:"reason"`
}

// Valid checks the wire fields, independently of whether a successful reply
// identifies a globally routable public address.
func (p AddressProbe) Valid() bool {
	if len(p.Observer) == 0 || len(p.Observer) > 64 {
		return false
	}
	for _, r := range p.Observer {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	if p.Status == "unavailable" {
		return p.PublicIP == ""
	}
	ip, err := netip.ParseAddr(p.PublicIP)
	return p.Status == "ok" && err == nil && !ip.Is4In6() && ip.Zone() == "" && ip.String() == p.PublicIP
}

// IsPublicAddress excludes scoped, mapped and non-routable addresses.
// IsGlobalUnicast also admits documentation, benchmarking and carrier NAT
// prefixes. Be conservative for special-purpose ranges and transition addresses.
func IsPublicAddress(ip netip.Addr) bool {
	if ip.Is4In6() || ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, reserved := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	} {
		if netip.MustParsePrefix(reserved).Contains(ip) {
			return false
		}
	}
	return true
}

// AssessAddress requires two distinct observers to agree for one active host source.
func AssessAddress(a AddressObservation, expectedIP string) AddressAssessment {
	local, err := netip.ParseAddr(a.LocalIP)
	if err != nil || !local.IsGlobalUnicast() || local.Is4In6() || local.Zone() != "" || a.Kind != "host" {
		return AddressAssessment{State: "excluded", Reason: "ineligible_source"}
	}
	if !a.Up {
		return AddressAssessment{State: "unverified", Reason: "interface_down"}
	}
	var observed string
	seen := make(map[string]bool)
	for _, probe := range a.Observations {
		key := strings.ToLower(probe.Observer)
		if !probe.Valid() || seen[key] || probe.Status != "ok" {
			return AddressAssessment{State: "unverified", Reason: "incomplete_observations"}
		}
		seen[key] = true
		addr, err := netip.ParseAddr(probe.PublicIP)
		if err != nil || !IsPublicAddress(addr) {
			return AddressAssessment{State: "unverified", Reason: "invalid_public_ip"}
		}
		if observed != "" && observed != probe.PublicIP {
			return AddressAssessment{State: "conflict", Reason: "observer_mismatch"}
		}
		observed = probe.PublicIP
	}
	if len(seen) != 2 {
		return AddressAssessment{State: "unverified", Reason: "incomplete_observations"}
	}
	if expectedIP != "" && expectedIP != observed {
		return AddressAssessment{State: "conflict", Reason: "expected_ip_mismatch", PublicIP: observed}
	}
	return AddressAssessment{State: "confirmed", Reason: "observers_agree", PublicIP: observed}
}
