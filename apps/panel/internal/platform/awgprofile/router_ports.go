package awgprofile

import (
	"net/netip"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// RouterRange describes an exact equal-length mapping to the owner's peer.
// Neither a LAN address nor a management listener is chosen by the panel.
type RouterRange struct {
	Transport string `json:"transport"`
	First     uint16 `json:"firstPort"`
	Last      uint16 `json:"lastPort"`
	PeerFirst uint16 `json:"peerFirst"`
}

// PortReply is private to the pinned owner connection.
type PortReply struct {
	OperationID      uuid.UUID     `json:"operationId"`
	DeviceID         uuid.UUID     `json:"deviceId"`
	BindingID        uuid.UUID     `json:"bindingId"`
	Generation       int           `json:"generation"`
	Revision         int64         `json:"revision"`
	DeliveryRevision int64         `json:"deliveryRevision"`
	ExternalIP       netip.Addr    `json:"externalIp"`
	ValidUntil       int64         `json:"validUntil"`
	TrustedLANOnly   bool          `json:"trustedLanOnly"`
	Ranges           []RouterRange `json:"ranges"`
}

func (p PortReply) ValidAt(now time.Time) bool {
	if p.OperationID == uuid.Nil || p.DeviceID == uuid.Nil || p.BindingID == uuid.Nil || (p.Generation != 1 && p.Generation != 3) || p.Revision < 1 || p.DeliveryRevision < 1 || !p.TrustedLANOnly || !p.ExternalIP.Is4() || !wire.IsPublicAddress(p.ExternalIP) || len(p.Ranges) == 0 || p.ValidUntil <= now.Unix() || p.ValidUntil > now.Add(wire.NativeGRELifetime).Unix() {
		return false
	}
	var prior RouterRange
	for _, r := range p.Ranges {
		if (r.Transport != "tcp" && r.Transport != "udp") || r.First == 0 || r.Last < r.First || r.PeerFirst == 0 || uint32(r.PeerFirst)+uint32(r.Last-r.First) > 65535 || r.Transport < prior.Transport || r.Transport == prior.Transport && r.First <= prior.Last {
			return false
		}
		prior = r
	}
	return true
}
