package amneziawg

import (
	"context"
	"encoding/hex"
	"net"
	"net/netip"
	"strings"
	"sync"
)

// Each enabled slot has its own binding, gate and lifecycle. In single
// mode the unused slot carries the same restriction and cannot launch.
// Configuration and journal preparation finish before the server starts.
type deviceLaunch struct {
	binding, iface, digest string
	prepared, lost         bool
	gate                   managedFence
	// Only concurrent inbound pushes need serialization across the pair.
	// Readiness checks and grants keep their own per-interface locks.
	pushMu  *sync.Mutex
	sibling *Adapter
}

func (a *Adapter) EnableManagedDeviceLeases(binding, iface, digest string) error {
	return a.enableManagedDeviceLeases([2]deviceLaunch{
		{binding: binding, iface: iface, digest: digest},
		{binding: binding, iface: iface, digest: digest},
	})
}

// EnableDualManagedDeviceLeases pins the generation order before either
// interface is permitted to start. Never partially assign a pair.
func (a *Adapter) EnableDualManagedDeviceLeases(binding0, binding3, digest string) error {
	if binding0 == binding3 || binding3 == "" || a.cfg.Inbound.Interface != "awg0" || a.v3 == nil || a.v3.cfg.Inbound.Interface != V3Interface {
		return ErrMultiDeviceInvalid
	}
	if !independentLeaseNetworks(a.cfg.Inbound, a.v3.cfg.Inbound) {
		return ErrMultiDeviceConflict
	}
	mu := new(sync.Mutex)
	return a.enableManagedDeviceLeases([2]deviceLaunch{
		{binding: binding0, iface: "awg0", digest: digest, pushMu: mu, sibling: a.v3},
		{binding: binding3, iface: V3Interface, digest: digest, pushMu: mu, sibling: a},
	})
}

func independentLeaseNetworks(one, other InboundConfig) bool {
	if one.PrivateKey == "" || other.PrivateKey == "" {
		return true
	}
	first, second := one.withDefaults(), other.withDefaults()
	a, errA := netip.ParsePrefix(first.Address)
	b, errB := netip.ParsePrefix(second.Address)
	return errA == nil && errB == nil && a.Addr().Is4() && b.Addr().Is4() && !a.Overlaps(b) && first.ListenPort != second.ListenPort
}

func (a *Adapter) enableManagedDeviceLeases(plan [2]deviceLaunch) error {
	binding, iface, digest := plan[0].binding, plan[0].iface, plan[0].digest
	pin, err := hex.DecodeString(digest)
	if !managedFenceSupported || !a.cfg.MultiDevice || a.v3 == nil || binding == "" ||
		iface != "awg0" && iface != V3Interface || err != nil || len(pin) != 32 ||
		strings.Trim(digest, "0") == "" || digest != strings.ToLower(digest) {
		return ErrMultiDeviceInvalid
	}
	for i, x := range a.both() {
		binding, iface := plan[i].binding, plan[i].iface
		selected := x.cfg.Inbound.Interface == iface
		retired := x.retiredConfigDigest != ""
		if retired && (!selected || x.deviceLeaseBinding != binding || x.cfg.Inbound.PrivateKey != "" || x.inboundID != "" && x.inboundID != binding || len(x.multiPeers) != 0) {
			return ErrMultiDeviceConflict
		}
		if x.deviceLaunch != nil || x.deviceLeases != nil || x.deviceLeaseMismatch || x.inboundUnconfirmed || x.started ||
			x.cfg.AwgQuickBin == "" || x.cfg.AwgBin == "" || x.cfg.SystemctlBin == "" ||
			x.cfg.Inbound.Chain != nil || len(x.cfg.Inbound.PostUp) != 0 || len(x.cfg.Inbound.PostDown) != 0 || len(x.peers) != 0 ||
			x.deviceLeaseBinding != "" && (!selected || x.deviceLeaseBinding != binding) ||
			x.cfg.Inbound.PrivateKey != "" && (!selected || x.inboundID != binding) ||
			!retired && x.cfg.Inbound.PrivateKey == "" && (x.inboundID != "" || len(x.multiPeers) > 0 || x.deviceLeaseBinding != "") {
			return ErrMultiDeviceConflict
		}
	}
	for i, x := range a.both() {
		x.deviceLaunch = &plan[i]
	}
	return nil
}

// Called with the selected slot's restartMu held. Grants cannot race
// enrollment. The stored-withdrawal decision still belongs to the server.
func (a *Adapter) launchClosed(ctx context.Context, up func() error) error {
	v := a.deviceLaunch
	if !v.prepared || v.gate != nil || v.iface != a.cfg.Inbound.Interface || v.binding != a.inboundID || a.deviceLeases != nil {
		return ErrMultiDeviceUnconfirmed
	}
	gate, err := v.start(ctx, up)
	if err != nil {
		a.setStarted(false)
		return err
	}
	v.gate = gate
	if err := a.enrollFenceLocked(ctx, v.binding, gate); err != nil {
		a.setStarted(false)
		return err
	}
	return nil
}

// Check the current net namespace rather than a possibly inherited sysfs.
func deviceLinkAbsent(name string) bool {
	links, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, link := range links {
		if link.Name == name {
			return false
		}
	}
	return true
}

func (v *deviceLaunch) release() error {
	gate := v.gate
	v.gate = nil
	return gate.Close()
}

// Keep the link watcher and deny rules active through cleanup. A managed
// slot only accepts built-in hooks, never operator-supplied shell commands.
func (a *Adapter) stopManagedLink(ctx context.Context) error {
	v := a.deviceLaunch
	if v.gate == nil {
		if v.lost || !deviceLinkAbsent(a.cfg.Inbound.Interface) {
			return ErrMultiDeviceUnconfirmed
		}
		return nil
	}
	defaults := InboundConfig{Address: a.cfg.Inbound.Address, Interface: v.iface}
	hooks := defaults.withDefaults().PostDown
	err := v.gate.removeLink(ctx, func() error {
		for _, hook := range hooks {
			args := strings.Fields(strings.ReplaceAll(hook, "%i", v.iface))
			if _, err := a.cfg.command(ctx, args[0], args[1:]...); err != nil {
				return ErrMultiDeviceUnconfirmed
			}
		}
		return nil
	})
	if closeErr := v.release(); err != nil || closeErr != nil || !deviceLinkAbsent(v.iface) {
		v.lost = true
		return ErrMultiDeviceUnconfirmed
	}
	a.setStarted(false)
	return nil
}

type managedFence interface {
	DeviceFence
	readyLink(context.Context, string) bool
	removeLink(context.Context, func() error) error
	Close() error
}
