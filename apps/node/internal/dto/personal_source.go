package dto

import "net/netip"

const PersonalSourcePath = "/v2/reconcilePersonalSource"

// PersonalSourceCommand is the standalone agent mirror of the panel wire.
type PersonalSourceCommand struct {
	UserID       string `json:"userId"`
	Revision     int64  `json:"revision"`
	BindingID    string `json:"bindingId"`
	XrayUUID     string `json:"xrayUuid"`
	LocalIP      string `json:"localIp"`
	LeaseID      string `json:"leaseId"`
	LeaseVersion int64  `json:"leaseVersion"`
	ExpiresAt    int64  `json:"expiresAt"` // Unix milliseconds UTC
}

type PersonalSourceAck struct {
	OK           bool   `json:"ok"`
	UserID       string `json:"userId"`
	Revision     int64  `json:"revision"`
	BindingID    string `json:"bindingId"`
	LeaseID      string `json:"leaseId"`
	LeaseVersion int64  `json:"leaseVersion"`
	ExpiresAt    int64  `json:"expiresAt"`
}

func ParsePersonalSourceIPv4(raw string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(raw)
	if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.String() != raw {
		return netip.Addr{}, false
	}
	first := ip.As4()[0]
	return ip, first != 0 && first < 240
}
