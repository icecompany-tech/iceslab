package amneziawg

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
)

// DeviceFenceLease is the exact inner address and absolute end of a
// peer's current authorization. A driver must honor both the absolute
// cutoff and the remaining monotonic time.
type DeviceFenceLease struct {
	IP    netip.Addr
	Until time.Time
}

// DeviceFence exclusively owns a continuously identified interface. Replace
// atomically narrows or opens traffic; Check independently reads the result.
// Neither method may reenter the adapter. An empty roster means deny all.
// The caller must establish ownership before exposing any traffic.
type DeviceFence interface {
	Replace(context.Context, string, []DeviceFenceLease) error
	Check(context.Context, string, []DeviceFenceLease) error
	// Renew may only change the timeout of a still-live grant. Checking
	// before submitting a batch is insufficient. The driver must enforce
	// the cutoff at commit or refuse renewal.
	Renew(context.Context, string, []DeviceFenceLease, time.Time) error
	// DenyAll must use an independent shutdown path when Replace fails.
	DenyAll(context.Context, string) error
}

// Only durable device revisions survive restarts. Re-enrollment starts
// closed, so a previously acknowledged command cannot restore a grant.
type deviceLeases struct {
	binding, iface, digest string
	fence                  DeviceFence
	now                    func() time.Time
	owners                 map[string]devicePermission
	ready                  bool
}

// DeviceLeaseTiming ties a permission to the exact authenticated request.
type DeviceLeaseTiming struct {
	Previous, Expires int64
	Request           [32]byte
	ReceiptOnly       bool
}

type devicePermission struct {
	request  [32]byte
	version  uint64
	previous int64
	until    time.Time
}

func (p devicePermission) live(now time.Time) bool {
	return now.Before(p.until) && now.Unix() < p.until.Unix()
}

func validDeviceInterval(count int, previous, expires int64, now time.Time) bool {
	if count == 0 {
		return previous == 0 && expires == 0
	}
	t := now.Unix()
	return t > 0 && expires > t && expires <= t+120 && (previous == 0 || previous > t && previous < expires)
}

// A rollback of the peer journal alone must never opt an interface out
// of timed access. This separate flag is only written on first enrollment.
// It is not evidence against rollback of the entire configuration directory.
func (a *Adapter) checkDeviceLeaseMarker() {
	raw, err := readRetiredFile(a.statePath() + ".lease")
	a.deviceLeaseMismatch = err != nil || (raw != nil) != (a.deviceLeaseBinding != "") ||
		string(raw) != a.deviceLeaseBinding
}

func (a *Adapter) requiresDeviceLease() bool {
	return a.deviceLaunch != nil || a.deviceLeaseMismatch || a.deviceLeaseBinding != ""
}

// EnrollDeviceFence is an explicit opt-in for one dedicated, confirmed
// binding. The v2 and legacy write paths are disabled even if the first
// close fails. A failed enrollment must not lead to service startup.
func (a *Adapter) EnrollDeviceFence(ctx context.Context, binding string, gate DeviceFence) error {
	if gate == nil {
		return ErrMultiDeviceInvalid
	}
	return a.withDeviceBinding(binding, "", false, func(target *Adapter) error {
		if target.deviceLaunch != nil {
			return ErrMultiDeviceConflict
		}
		return target.enrollFenceLocked(ctx, binding, gate)
	})
}

// EnrollDualDeviceFences is for two already configured, dedicated links.
// Keep both slots locked until both filters have confirmed the empty roster.
// If enrollment fails, abort startup. A closed slot must not revert to v2.
func (a *Adapter) EnrollDualDeviceFences(ctx context.Context, first, second string, gate0, gate3 DeviceFence) error {
	if a.v3 == nil || !a.cfg.MultiDevice || first == "" || second == "" || first == second || gate0 == nil || gate3 == nil {
		return ErrMultiDeviceInvalid
	}
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.v3.restartMu.Lock()
	defer a.v3.restartMu.Unlock()
	if !independentLeaseNetworks(a.cfg.Inbound, a.v3.cfg.Inbound) || a.inboundID != first || a.v3.inboundID != second || a.cfg.Inbound.Interface != "awg0" || a.v3.cfg.Inbound.Interface != V3Interface ||
		a.deviceLaunch != nil || a.v3.deviceLaunch != nil || a.inboundUnconfirmed || a.v3.inboundUnconfirmed || a.deviceLeases != nil || a.v3.deviceLeases != nil {
		return ErrMultiDeviceConflict
	}
	if err := a.enrollFenceLocked(ctx, first, gate0); err != nil {
		return err
	}
	if err := a.v3.enrollFenceLocked(ctx, second, gate3); err != nil {
		a.deviceLeases.ready = false
		return err
	}
	return nil
}

// The caller holds restartMu for the entire launch and enrollment.
func (target *Adapter) enrollFenceLocked(ctx context.Context, binding string, gate DeviceFence) error {
	digest, err := target.BindingDigest()
	if err != nil {
		return err
	}
	target.mu.Lock()
	if target.deviceLeaseMismatch || target.deviceLeases != nil || len(target.peers) != 0 ||
		target.deviceLeaseBinding != "" && target.deviceLeaseBinding != binding {
		target.mu.Unlock()
		return ErrMultiDeviceConflict
	}
	l := &deviceLeases{binding: binding, iface: target.cfg.Inbound.withDefaults().Interface, digest: digest,
		fence: gate, now: time.Now, owners: make(map[string]devicePermission)}
	initial := target.deviceLeaseBinding == ""
	target.deviceLeases = l
	target.deviceLeaseBinding = binding
	target.mu.Unlock()
	if initial {
		if err := atomicfile.Write(target.statePath()+".lease", []byte(binding), 0600); err != nil {
			return err
		}
	}
	if err := l.replace(ctx, []DeviceFenceLease{}); err != nil {
		return target.isolateDeviceLeases(ctx)
	}
	if err := target.saveState(); err != nil {
		return err
	}
	l.ready = true
	return nil
}

func (l *deviceLeases) replace(ctx context.Context, peers []DeviceFenceLease) error {
	if ctx.Err() != nil || l.fence.Replace(ctx, l.iface, peers) != nil || l.fence.Check(ctx, l.iface, peers) != nil || ctx.Err() != nil {
		return ErrMultiDeviceUnconfirmed
	}
	return nil
}

// Lost confirmation followed by a failed compensating write must not
// allow another issue. Recovery requires a fresh, closed enrollment.
func (a *Adapter) isolateDeviceLeases(parent context.Context) error {
	l := a.deviceLeases
	l.ready = false
	clear(l.owners)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
	defer cancel()
	if l.fence.DenyAll(ctx, l.iface) != nil || l.fence.Check(ctx, l.iface, []DeviceFenceLease{}) != nil || ctx.Err() != nil {
		// Only a managed, exclusively enrolled interface may be taken down.
		// Never acknowledge the failed operation even if teardown succeeds.
		if a.deviceLaunch == nil && a.cfg.AwgQuickBin != "" {
			stop, done := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
			defer done()
			_, _ = a.cfg.command(stop, a.cfg.AwgQuickBin, "down", l.iface)
			if peerInterfaceAbsent(l.iface) {
				a.setStarted(false)
				return ErrMultiDeviceUnconfirmed
			}
		}
		return errors.Join(ErrMultiDeviceUnconfirmed, errors.New("AWG isolation unconfirmed"))
	}
	return ErrMultiDeviceUnconfirmed
}

// Under restartMu, close the gate before teardown, and inhibit any future
// opens even if the device manager cannot yet confirm the close.
func (a *Adapter) closeDeviceLeases(ctx context.Context) error {
	if v := a.deviceLaunch; v != nil && v.gate == nil {
		if v.lost {
			return ErrMultiDeviceUnconfirmed
		}
		return nil
	}
	l := a.deviceLeases
	if l == nil {
		return nil
	}
	l.ready = false
	clear(l.owners)
	if l.replace(ctx, []DeviceFenceLease{}) != nil {
		return a.isolateDeviceLeases(ctx)
	}
	return nil
}

func (a *Adapter) closeDeviceOwner(owner string) error {
	l := a.deviceLeases
	if l == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	delete(l.owners, owner)
	peers := a.liveDeviceLeases()
	if peers == nil || l.replace(ctx, peers) != nil {
		return a.isolateDeviceLeases(ctx)
	}
	return nil
}

// Must hold restartMu. Prune on the current roster as well as the timer:
// in particular, a later update must never readmit a removed account.
// CheckBindingDeviceLease proves current readiness without granting access,
// renewing a deadline, pruning an owner or changing the kernel rules.
func (a *Adapter) CheckBindingDeviceLease(ctx context.Context, binding, digest string) error {
	return a.withDeviceBinding(binding, digest, true, func(target *Adapter) error {
		l := target.deviceLeases
		if l == nil || !l.ready || l.binding != binding || l.digest != digest || ctx.Err() != nil {
			return ErrMultiDeviceConflict
		}
		peers := target.deviceLeaseRoster(false)
		if peers == nil || l.fence.Check(ctx, l.iface, peers) != nil || ctx.Err() != nil {
			return ErrMultiDeviceConflict
		}
		if launch := target.deviceLaunch; launch != nil && (launch.gate == nil || launch.lost || !launch.gate.readyLink(ctx, l.iface)) {
			return ErrMultiDeviceConflict
		}
		return nil
	})
}

func (a *Adapter) liveDeviceLeases() []DeviceFenceLease {
	return a.deviceLeaseRoster(true)
}

func (a *Adapter) deviceLeaseRoster(prune bool) []DeviceFenceLease {
	l := a.deviceLeases
	now := l.now()
	peers := make([]DeviceFenceLease, 0)
	a.mu.Lock()
	defer a.mu.Unlock()
	for owner, p := range l.owners {
		if !p.live(now) || a.multiBlocked[owner] || a.removalPending[owner] ||
			a.multiVersions[owner] != p.version || len(a.multiPeers[owner]) == 0 {
			if prune {
				delete(l.owners, owner)
			}
			continue
		}
		for _, peer := range a.multiPeers[owner] {
			ip, err := netip.ParsePrefix(peer.AllowedIP)
			if err != nil || ip.Bits() != 32 || !ip.Addr().Is4() || !ip.Addr().IsPrivate() {
				return nil
			}
			peers = append(peers, DeviceFenceLease{IP: ip.Addr(), Until: p.until})
		}
	}
	slices.SortFunc(peers, func(a, b DeviceFenceLease) int { return a.IP.Compare(b.IP) })
	return peers
}

func (a *Adapter) ApplyBindingDeviceLease(ctx context.Context, binding string, set UserDeviceSet, digest string, timing DeviceLeaseTiming) error {
	if len(set.Devices) == 0 && digest != "" {
		return ErrBindingDigestInvalid
	}
	if len(set.Devices) == 0 && a.deviceLaunch != nil {
		for _, x := range a.deviceSlots(binding) {
			x.restartMu.Lock()
			if x.deviceLaunch == nil || x.deviceLaunch.binding != binding || x.deviceLaunch.iface != x.cfg.Inbound.Interface {
				x.restartMu.Unlock()
				continue
			}
			if x.retiredConfigDigest != "" {
				defer x.restartMu.Unlock()
				return x.confirmRetiredWithdrawal(ctx, binding, set, timing)
			}
			x.restartMu.Unlock()
			break
		}
	}
	return a.withDeviceBinding(binding, digest, len(set.Devices) > 0, func(target *Adapter) error {
		l := target.deviceLeases
		if l == nil || !l.ready || l.binding != binding || len(set.Devices) > 0 && l.digest != digest {
			return ErrMultiDeviceConflict
		}
		return target.syncLeasedDevices(ctx, set, timing)
	})
}

// The binding stays locked from validation through read-back.
func (a *Adapter) syncLeasedDevices(ctx context.Context, set UserDeviceSet, timing DeviceLeaseTiming) error {
	previous, expires := timing.Previous, timing.Expires
	l := a.deviceLeases
	now := l.now()
	receiptOnly := timing.ReceiptOnly || previous > 0 && previous <= now.Unix()
	if ctx.Err() != nil || timing.Request == [32]byte{} || set.Devices == nil || len(set.Devices) > 256 || set.Version == 0 || set.UserID == "" ||
		(!receiptOnly && !validDeviceInterval(len(set.Devices), previous, expires, now) ||
			receiptOnly && (previous <= 0 || len(set.Devices) == 0 || expires <= now.Unix() || previous >= expires || expires-previous >= 120)) {
		return ErrMultiDeviceInvalid
	}
	for _, peer := range set.Devices {
		ip, err := netip.ParseAddr(peer.AllowedIP)
		if err != nil || !ip.Is4() || !ip.IsPrivate() {
			return ErrMultiDeviceInvalid
		}
	}
	a.mu.Lock()
	version := a.multiVersions[set.UserID]
	same := version == set.Version && multiDevicesEqual(a.multiPeers[set.UserID], set.Devices)
	blocked := a.multiBlocked[set.UserID]
	if same && len(set.Devices) == 0 && a.deviceLaunch != nil && a.retiredLeaseRequests[set.UserID] != timing.Request {
		blocked = true
	}
	a.mu.Unlock()
	if blocked || version > set.Version || version == set.Version && !same {
		return ErrMultiDeviceVersion
	}

	old, known := l.owners[set.UserID]
	if same && len(set.Devices) != 0 {
		if !known || old.version != version || !old.live(now) {
			return ErrMultiDeviceVersion
		}
		exact := old.previous == previous && old.until.Unix() == expires
		if exact && timing.Request != old.request || !exact && (receiptOnly || old.until.Unix() != previous) {
			return ErrMultiDeviceVersion
		}
		// Read back only this owner's already committed grant. In particular
		// the v2 retry path can write a dirty journal belonging to a neighbor.
		a.mu.Lock()
		pending := a.removalPending[set.UserID]
		current := a.multiPeers[set.UserID]
		a.mu.Unlock()
		if pending {
			return ErrMultiDeviceUnconfirmed
		}
		for _, peer := range current {
			if _, err := a.resolveDevicePSK(peer); err != nil {
				return err
			}
		}
		live := a.liveDeviceLeases()
		if live == nil || l.fence.Check(ctx, l.iface, live) != nil || !old.live(l.now()) || ctx.Err() != nil {
			return ErrMultiDeviceUnconfirmed
		}
		if exact {
			return nil
		} // Never reset a timer for an exact retry.
	} else {
		if receiptOnly || previous != 0 {
			return ErrMultiDeviceVersion
		}
		// A malformed replacement must not first revoke a healthy grant.
		if len(set.Devices) > 0 {
			a.mu.Lock()
			prepared, err := a.prepareMultiDevicesLocked(set)
			current := a.multiPeers[set.UserID]
			reduction := !a.removalPending[set.UserID] && len(prepared) < len(current)
			for id, peer := range prepared {
				reduction = reduction && current[id] == peer
			}
			a.mu.Unlock()
			if err != nil {
				return err
			}
			if reduction && known && old.version == version && old.live(now) {
				if expires > old.until.Unix() {
					return ErrMultiDeviceVersion
				}
				if expires == old.until.Unix() {
					return a.reduceLeasedDevices(ctx, set, timing, old, current, prepared)
				}
			}
		}
		// Close before changing key/IP ownership, including after a lost ACK.
		delete(l.owners, set.UserID)
		peers := a.liveDeviceLeases()
		if peers == nil || l.replace(ctx, peers) != nil {
			return a.isolateDeviceLeases(ctx)
		}
		if !validDeviceInterval(len(set.Devices), previous, expires, l.now()) {
			return ErrMultiDeviceInvalid
		}
		if err := a.syncDevicesWithReceipt(set, true, timing.Request); err != nil {
			return err
		}
		if len(set.Devices) == 0 {
			return nil
		}
	}
	p := devicePermission{request: timing.Request, version: set.Version, previous: previous, until: now.Add(time.Unix(expires, 0).Sub(now))}
	if !p.live(l.now()) {
		return ErrMultiDeviceUnconfirmed
	}
	l.owners[set.UserID] = p
	live := a.liveDeviceLeases()
	if _, present := l.owners[set.UserID]; present && live != nil && ctx.Err() == nil {
		var ok bool
		if previous != 0 {
			ok = old.live(l.now()) && l.fence.Renew(ctx, l.iface, live, old.until) == nil &&
				l.fence.Check(ctx, l.iface, live) == nil
		} else {
			ok = l.replace(ctx, live) == nil
		}
		if ok && ctx.Err() == nil && p.live(l.now()) {
			return nil
		}
	}
	// The kernel may have applied the update even when its reply was lost.
	// Do not restore the old permission on an uncertain result.
	return a.failDeviceLease(ctx, set.UserID)
}

// Keep the exact kernel deadlines and remove only the withdrawn addresses
// before changing the peer roster. restartMu serializes the transition.
func (a *Adapter) reduceLeasedDevices(ctx context.Context, set UserDeviceSet, timing DeviceLeaseTiming, old devicePermission, current, retained map[string]Peer) error {
	l := a.deviceLeases
	live := a.liveDeviceLeases()
	if live == nil || l.fence.Check(ctx, l.iface, live) != nil || !old.live(l.now()) {
		return a.failDeviceLease(ctx, set.UserID)
	}
	removed := make(map[string]bool, len(current)-len(retained))
	for id, peer := range current {
		if _, keep := retained[id]; !keep {
			removed[peer.AllowedIP] = true
		}
	}
	narrowed := slices.DeleteFunc(live, func(peer DeviceFenceLease) bool {
		return removed[netip.PrefixFrom(peer.IP, 32).String()]
	})
	if l.replace(ctx, narrowed) != nil || !old.live(l.now()) {
		return a.failDeviceLease(ctx, set.UserID)
	}
	if err := a.syncDevicesLocked(set, true); err != nil {
		return errors.Join(err, a.failDeviceLease(ctx, set.UserID))
	}
	if l.fence.Check(ctx, l.iface, narrowed) != nil || !old.live(l.now()) || ctx.Err() != nil {
		return a.failDeviceLease(ctx, set.UserID)
	}
	old.previous, old.version, old.request = timing.Previous, set.Version, timing.Request
	l.owners[set.UserID] = old
	return nil
}

func (a *Adapter) failDeviceLease(ctx context.Context, owner string) error {
	l := a.deviceLeases
	delete(l.owners, owner)
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	peers := a.liveDeviceLeases()
	if peers == nil || l.replace(cleanup, peers) != nil {
		return a.isolateDeviceLeases(ctx)
	}
	return ErrMultiDeviceUnconfirmed
}
