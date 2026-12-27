package contract

import (
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"
)

const (
	PersonalSourcePath      = "/v2/reconcilePersonalSource"
	PersonalSourceMaxRemain = 120 * time.Second
	// PersonalSourceCapability is the exact health/inventory key used by the
	// panel to admit an Xray personal-source command. It is a capability fact,
	// not proof that a lease or route is currently active.
	PersonalSourceCapability = "personalSourceV1"
)

var ErrInvalidPersonalSourceCommand = errors.New("invalid personal source command")

// PersonalSourceCommand grants one already-authorized VLESS/Xray binding a
// private local source. It contains no secret other than the existing Xray
// identity UUID and never carries a public address.
type PersonalSourceCommand struct {
	UserID       string `json:"userId"`
	Revision     int64  `json:"revision"`
	BindingID    string `json:"bindingId"`
	XrayUUID     string `json:"xrayUuid"`
	LocalIP      string `json:"localIp"`
	LeaseID      string `json:"leaseId"`
	LeaseVersion int64  `json:"leaseVersion"`
	ExpiresAt    int64  `json:"expiresAt"`
}

// PersonalSourceACK is deliberately closed at the transport layer. It echoes
// only the fence and identity, never an IP, credential or agent detail.
type PersonalSourceACK struct {
	OK           bool   `json:"ok"`
	UserID       string `json:"userId"`
	Revision     int64  `json:"revision"`
	BindingID    string `json:"bindingId"`
	LeaseID      string `json:"leaseId"`
	LeaseVersion int64  `json:"leaseVersion"`
	ExpiresAt    int64  `json:"expiresAt"`
}

func (c PersonalSourceCommand) Validate(now time.Time) error {
	if !canonicalUUID(c.UserID) || c.Revision <= 0 || !canonicalUUID(c.BindingID) ||
		!canonicalUUID(c.XrayUUID) || !canonicalUUID(c.LeaseID) || c.LeaseVersion <= 0 || c.ExpiresAt <= 0 {
		return ErrInvalidPersonalSourceCommand
	}
	local, err := netip.ParseAddr(c.LocalIP)
	if err != nil || !local.Is4() || local.Is4In6() || local.String() != c.LocalIP || !local.IsGlobalUnicast() {
		return ErrInvalidPersonalSourceCommand
	}
	if first := local.As4()[0]; first == 0 || first >= 240 {
		return ErrInvalidPersonalSourceCommand
	}
	expires := time.UnixMilli(c.ExpiresAt)
	remaining := expires.Sub(now.UTC())
	if remaining <= 0 || remaining > PersonalSourceMaxRemain {
		return ErrInvalidPersonalSourceCommand
	}
	return nil
}

func (a PersonalSourceACK) Matches(c PersonalSourceCommand) bool {
	return a.OK && a.UserID == c.UserID && a.Revision == c.Revision && a.BindingID == c.BindingID &&
		a.LeaseID == c.LeaseID && a.LeaseVersion == c.LeaseVersion && a.ExpiresAt == c.ExpiresAt
}

func canonicalUUID(raw string) bool {
	id, err := uuid.Parse(raw)
	return err == nil && id != uuid.Nil && id.String() == raw
}
