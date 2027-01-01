package amneziawg

import (
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

var (
	ErrBindingDigestInvalid  = errors.New("invalid amneziawg binding digest")
	ErrBindingDigestMismatch = errors.New("amneziawg binding digest mismatch")
)

// BindingDigest returns the digest of the currently confirmed inbound.
// Callers which need a binding-specific value should use BindingDigestForBinding.
func (a *Adapter) BindingDigest() (string, error) {
	a.mu.Lock()
	in := a.cfg.Inbound
	confirmed := in.PrivateKey != "" && !a.inboundUnconfirmed
	a.mu.Unlock()
	if !confirmed {
		return "", ErrMultiDeviceUnconfirmed
	}
	return bindingDigestForInbound(in)
}

// BindingDigestForInbound computes the protocol digest for a confirmed
// inbound configuration. It is exported for the server-side contract tests;
// callers serving a live binding should prefer BindingDigestForBinding.
func BindingDigestForInbound(in InboundConfig) (string, error) {
	return bindingDigestForInbound(in)
}

// BindingDigestForBinding returns the digest for the confirmed interface that
// currently carries bindingID. It is intentionally read-only and is useful to
// the mTLS protocol harness when constructing a signed synthetic snapshot.
func (a *Adapter) BindingDigestForBinding(bindingID string) (string, error) {
	if bindingID == "" || strings.IndexByte(bindingID, 0) >= 0 {
		return "", ErrMultiDeviceInvalid
	}
	interfaces := a.deviceSlots(bindingID)
	for _, iface := range interfaces {
		iface.restartMu.Lock()
		defer iface.restartMu.Unlock()
	}
	var target *Adapter
	for _, iface := range interfaces {
		iface.mu.Lock()
		matches := iface.inboundID == bindingID
		configured := iface.cfg.Inbound.PrivateKey != "" && !iface.inboundUnconfirmed
		iface.mu.Unlock()
		if matches && configured {
			if target != nil {
				return "", ErrMultiDeviceConflict
			}
			target = iface
		}
	}
	if target == nil {
		return "", ErrMultiDeviceNotFound
	}
	return target.BindingDigest()
}

// ApplyBindingDeviceSnapshotWithDigest is the digest-protected HTTP entry
// point. It takes the same generation locks as ApplyInbound before reading the
// confirmed inbound, so a binding cannot be replaced between verification and
// the peer update. Empty device sets are explicit revocations and carry no
// digest.
func (a *Adapter) ApplyBindingDeviceSnapshotWithDigest(bindingID string, set UserDeviceSet, supplied string) error {
	return a.applyBindingDeviceSnapshot(bindingID, set, supplied, true)
}

func (a *Adapter) applyBindingDeviceSnapshot(bindingID string, set UserDeviceSet, supplied string, protect bool) error {
	if !a.cfg.MultiDevice {
		return ErrMultiDeviceDisabled
	}
	if bindingID == "" || strings.IndexByte(bindingID, 0) >= 0 {
		return ErrMultiDeviceInvalid
	}
	if len(set.Devices) == 0 && supplied != "" {
		return ErrBindingDigestInvalid
	}
	return a.withDeviceBinding(bindingID, supplied, protect && len(set.Devices) > 0, func(target *Adapter) error {
		if target.requiresDeviceLease() {
			return ErrMultiDeviceConflict
		}
		return target.syncDevicesLocked(set, true)
	})
}

// Managed dual bindings are immutable after startup. A slow read-back
// on one interface must not hold the other interface's renewal lock.
// Ordinary bindings can move, so a lookup still locks both generations.
func (a *Adapter) deviceSlots(binding string) []*Adapter {
	if a.deviceLaunch == nil || a.v3 == nil || a.v3.deviceLaunch == nil || a.deviceLaunch.binding == a.v3.deviceLaunch.binding {
		return a.both()
	}
	switch binding {
	case a.deviceLaunch.binding:
		return []*Adapter{a}
	case a.v3.deviceLaunch.binding:
		return []*Adapter{a.v3}
	default:
		return nil
	}
}

func (a *Adapter) withDeviceBinding(bindingID, supplied string, protect bool, fn func(*Adapter) error) error {
	if !a.cfg.MultiDevice {
		return ErrMultiDeviceDisabled
	}
	if bindingID == "" || strings.IndexByte(bindingID, 0) >= 0 {
		return ErrMultiDeviceInvalid
	}
	interfaces := a.deviceSlots(bindingID)
	for _, iface := range interfaces {
		iface.restartMu.Lock()
		defer iface.restartMu.Unlock()
	}
	var target *Adapter
	for _, iface := range interfaces {
		iface.mu.Lock()
		matches := iface.inboundID == bindingID
		configured := iface.cfg.Inbound.PrivateKey != "" && !iface.inboundUnconfirmed
		in := iface.cfg.Inbound
		iface.mu.Unlock()
		if !matches {
			continue
		}
		if target != nil || !configured {
			return ErrMultiDeviceConflict
		}
		target = iface
		if protect {
			if !validBindingDigest(supplied) {
				return ErrBindingDigestInvalid
			}
			want, err := bindingDigestForInbound(in)
			if err != nil {
				return ErrBindingDigestMismatch
			}
			if want != supplied {
				return ErrBindingDigestMismatch
			}
		}
	}
	if target == nil {
		return ErrMultiDeviceNotFound
	}
	return fn(target)
}

func validBindingDigest(raw string) bool {
	if len(raw) != sha256.Size*2 || raw != strings.ToLower(raw) {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

func bindingDigestForInbound(in InboundConfig) (string, error) {
	in = in.withDefaults()
	key, err := base64.StdEncoding.Strict().DecodeString(in.PrivateKey)
	if err != nil || len(key) != 32 {
		return "", ErrBindingDigestMismatch
	}
	priv, err := ecdh.X25519().NewPrivateKey(key)
	if err != nil {
		return "", ErrBindingDigestMismatch
	}
	public := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
	var shape any
	if in.Geometry == nil {
		shape = []any{1, in.ListenPort, public, in.Address, in.Jc, in.Jmin, in.Jmax,
			in.S1, in.S2, in.S3, in.S4, in.H1, in.H2, in.H3, in.H4,
			in.I1, in.I2, in.I3, in.I4, in.I5}
	} else {
		g := in.Geometry
		shape = []any{3, in.ListenPort, public, in.Address, g.MTU, g.Jc, g.Jmin, g.Jmax,
			g.S1, g.S2, g.S3, g.S4,
			[]int64{g.H1.Lo, g.H1.Hi}, []int64{g.H2.Lo, g.H2.Hi}, []int64{g.H3.Lo, g.H3.Hi}, []int64{g.H4.Lo, g.H4.Hi},
			g.I1, g.I2, g.I3, g.I4, g.I5, g.HeaderProtectionKey,
			[]int64{g.ContentPaddingAddition.Lo, g.ContentPaddingAddition.Hi},
			[]int64{g.RekeyAfterTime.Lo, g.RekeyAfterTime.Hi}, []int64{g.RekeyTimeout.Lo, g.RekeyTimeout.Hi},
			[]int64{g.RejectAfterTime.Lo, g.RejectAfterTime.Hi}, []int64{g.KeepaliveTimeout.Lo, g.KeepaliveTimeout.Hi},
			[]int64{g.MaxHandshakeAttempts.Lo, g.MaxHandshakeAttempts.Hi}, g.RandomTrailers}
	}
	raw, err := json.Marshal(shape)
	if err != nil {
		return "", ErrBindingDigestMismatch
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
