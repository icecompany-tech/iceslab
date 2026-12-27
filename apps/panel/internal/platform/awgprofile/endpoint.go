package awgprofile

import "net/netip"

// ValidEndpointIPv4 is shared by owner issuance and local file export.
// The owner service has a configured IPv4 address, never a client-supplied host.
func ValidEndpointIPv4(ip netip.Addr) bool {
	return ip.Is4() && !ip.IsUnspecified() && !ip.IsMulticast() && ip.As4() != [4]byte{255, 255, 255, 255}
}
