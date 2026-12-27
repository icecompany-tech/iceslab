package ipchecks

import (
	"net/netip"
	"time"
)

const MaxSourceSnapshotAge = 2 * time.Minute

func (s SourceSnapshot) validate(def VersionedDefinition, path PathProof, now time.Time) error {
	if s.Ref != def.Ref() || s.NodeID != def.NodeID || s.AddressID != def.AddressID ||
		s.SourceIP != def.SourceIP || s.RouteID != def.RouteID || s.DNSRouteID != def.DNSRouteID ||
		s.SourceIP != path.SourceIP || s.RouteID != path.RouteID || s.DNSRouteID != path.DNSRouteID ||
		s.PublicIP != path.ObservedPublicIP || s.Generation == "" || s.Revision == "" || s.ExpectationVersion == "" || s.ObservedAt.IsZero() {
		return ErrSourceSnapshot
	}
	if !now.After(s.ObservedAt) || now.Sub(s.ObservedAt) > MaxSourceSnapshotAge {
		return ErrSourceSnapshot
	}
	if !validIP(s.SourceIP) || !publicEvidenceIP(s.PublicIP) {
		return ErrSourceSnapshot
	}
	return nil
}

func parseCanonicalIP(value string) (netip.Addr, error) {
	address, err := netip.ParseAddr(value)
	if err != nil || address.Is4In6() || address.Zone() != "" || address.String() != value {
		return netip.Addr{}, ErrSourceSnapshot
	}
	return address, nil
}
