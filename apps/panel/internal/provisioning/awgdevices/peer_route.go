package awgdevices

import "errors"

// ErrPeerRevision means the peer is unchanged but the roster is in transition or newer.
var ErrPeerRevision = errors.New("newer confirmed AWG roster")

// PeerRef identifies a device and the exact delivery acknowledgement authorizing it.
type PeerRef struct {
	Identity
	Target
	DeviceRevision   int64
	DeliveryRevision int64
}
