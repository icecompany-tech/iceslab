package amneziawg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

const Name = "amneziawg"

const defaultConfigDir = "/etc/amnezia/amneziawg"

const defaultSyncTimeout = 10 * time.Second

// Config is the per-instance settings for an AmneziaWGAdapter.
type Config struct {
	// Inbound is the static interface settings (keys, ports, obfuscation).
	// Slice 23 will move these into the inbounds table per node.
	Inbound InboundConfig

	// ConfigPath is where awg-quick / awg syncconf read the interface config
	// from. Default "/etc/amnezia/amneziawg/<iface>.conf".
	ConfigPath string

	// AwgBin / AwgQuickBin / SystemctlBin are CLI paths. When AwgQuickBin is
	// empty the adapter runs in **config-only mode**: it writes the config
	// file but never invokes any CLI. That mode is what tests and dev
	// environments without amneziawg installed use.
	AwgBin       string
	AwgQuickBin  string
	SystemctlBin string

	// MultiDevice enables the explicit versioned multi-device API. Legacy
	// AddUser/RemoveUser remains unchanged when it is false.
	MultiDevice bool
	// DevicePSK resolves a versioned device's local PSK by public key. Empty
	// with no error means that the device has no PSK. The lookup must not
	// reenter the adapter. Both AWG generations share the same provider.
	DevicePSK func(publicKey string) (key string, err error)

	// SyncTimeout caps how long `awg syncconf` may run before we bail out
	// and trigger the systemctl-restart fallback. Default 10s.
	//
	// The fallback exists because we've seen `awg syncconf` hang on a known
	// kernel-module bug; without a timeout the panel queue would stall.
	SyncTimeout time.Duration

	// ModuleVersion and ModuleSrcVersion: the module bootstrap-amneziawg.sh
	// built, from its env block (AMNEZIAWG_MODULE_VERSION,
	// AMNEZIAWG_MODULE_SRCVERSION). See CoreVersion. Empty on a node installed
	// before Р В Р’В¤7.1.
	ModuleVersion    string
	ModuleSrcVersion string

	// runCmd is an injection point for tests. nil Р Р†РІР‚В РІР‚в„ў real exec.CommandContext.
	runCmd func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Optional injection for failures on either side of the atomic state rename.
	writeStateFile func(string, []byte, os.FileMode) error
}

// Adapter implements core.CoreAdapter for AmneziaWG.
type Adapter struct {
	cfg    Config
	logger *slog.Logger

	// restartMu serializes the slow config IO (awg-quick up/down, `awg
	// syncconf`, systemctl restart) so at most one reload runs at a time. mu
	// guards only the in-memory state below and is NEVER held across a CLI
	// fork. Lock order is always restartMu -> mu; no path upgrades mu to
	// restartMu, so the two can't deadlock (AWG#10).
	restartMu            sync.Mutex
	statsMu              sync.Mutex // serializes dump and delta calculation without holding mu over I/O
	mu                   sync.Mutex
	peers                map[string]Peer // key: userId
	peerRetirements      map[string]peerRetirement
	multiPeers           map[string]map[string]Peer
	deviceJournal        string
	multiVersions        map[string]uint64
	deviceLeases         *deviceLeases
	deviceLaunch         *deviceLaunch
	retiredLeaseRequests map[string][32]byte
	deviceLeaseBinding   string
	deviceLeaseMismatch  bool
	dormantVersions      map[string]map[string]uint64
	multiPending         map[string]UserDeviceSet
	multiPendingRevoke   map[string]string
	multiStateDirty      bool
	// A full account withdrawal has a different revision domain from
	// device reservations. No device-set version can reopen this fence.
	multiBlocked   map[string]bool
	removalPending map[string]bool
	removalOnly    map[string]uint64
	started        bool
	// lastStats holds the previous cumulative kernel counters per peer, keyed
	// by PublicKey to match `awg show dump`. GetStats diffs against it so the
	// panel ingests per-poll DELTAS (the same contract the xray adapter meets
	// via `statsquery -reset`). Rebuilt every poll: a pubkey's absence means
	// "first sight" (fresh agent start or just-added peer) and reports zero, so
	// an agent restart over a still-up interface never re-bills the lifetime.
	lastStats map[string]peerCounters

	// N3 - cached `awg show` health probe (guarded by mu). Healthy() serves
	// healthResult and refreshes in the background once older than
	// healthProbeTTL, so the hot health path never forks the CLI inline.
	healthCheckedAt time.Time
	healthResult    bool
	healthProbing   bool

	// legacyDropped: dropLegacyMasquerade has run in this process (E37).
	legacyDropped bool

	// What `awg --version` answered, remembered until the binary on disk
	// changes. Installed() runs on every healthcheck poll, so it cannot fork
	// each time; and "once per agent" was wrong, because bootstrap-amneziawg.sh
	// replaces the tools under a running agent (the ru-02 repair is exactly
	// that), and the node kept saying "not amneziawg" until a restart.
	tools core.VersionProbe
	// The last non-amneziawg answer already warned about (guarded by mu), so
	// a wrong binary is logged once per binary, not once per poll.
	toolsWarned string

	// v3 carries the node's 3.1 interface (t07-6), beside this 1.x one. An
	// adapter of the same kind with one interface of its own, so everything
	// the 1.x interface does (peers, counters, health, bounce, sweep) it does
	// unchanged; this one hands it the 3.1 inbound and each user's 3.1
	// address. nil on the 3.1 adapter itself, and on adapters built in tests.
	v3 *Adapter
	// inboundID is the binding the interface was last applied from, guarded
	// by mu. RetainInbounds takes the interface down when a push stops
	// carrying it. Empty from a panel that sends no id: then nothing is
	// retired by id, as before.
	inboundID           string
	pendingBinding      string
	inboundUnconfirmed  bool   // a failed reload requires a complete binding apply
	retiredConfigDigest string // hash of our last bootable render, before discarding its key
	pendingRetiredPeer  string // a failed state write may already have renamed the file
}

// V3Interface is the name of the 3.1 interface. Its own name, so awg-quick
// finds its own file (/etc/amnezia/amneziawg/awg3.conf) and the kernel keeps
// the two links apart.
const V3Interface = "awg3"

type peerCounters struct {
	rx int64
	tx int64
}

func New(cfg Config, logger *slog.Logger) *Adapter {
	if cfg.ConfigPath == "" {
		cfg.ConfigPath = filepath.Join(defaultConfigDir, cfg.Inbound.withDefaults().Interface+".conf")
	}
	if cfg.SyncTimeout == 0 {
		cfg.SyncTimeout = defaultSyncTimeout
	}
	a := newOne(cfg, logger)
	if cfg.Inbound.Interface != V3Interface {
		v3 := cfg
		v3.Inbound = InboundConfig{Interface: V3Interface}
		v3.ConfigPath = filepath.Join(filepath.Dir(cfg.ConfigPath), V3Interface+".conf")
		a.v3 = newOne(v3, logger)
	}
	return a
}

func newOne(cfg Config, logger *slog.Logger) *Adapter {
	a := &Adapter{
		cfg:           cfg,
		logger:        logger,
		peers:         make(map[string]Peer),
		multiPeers:    make(map[string]map[string]Peer),
		multiVersions: make(map[string]uint64),
		multiBlocked:  make(map[string]bool), removalPending: make(map[string]bool), removalOnly: make(map[string]uint64),
		multiPending:       make(map[string]UserDeviceSet),
		multiPendingRevoke: make(map[string]string),
		lastStats:          make(map[string]peerCounters),
	}
	a.peerRetirements = make(map[string]peerRetirement)
	// Before Start and before the first push: the interface the kernel kept
	// up is matched by what the previous agent applied to it (A-114).
	a.loadState()
	a.checkDeviceLeaseMarker()
	return a
}

// both is this adapter and its 3.1 one, when there is one.
func (a *Adapter) both() []*Adapter {
	if a.v3 == nil {
		return []*Adapter{a}
	}
	return []*Adapter{a, a.v3}
}

func (cfg *Config) command(ctx context.Context, name string, args ...string) ([]byte, error) {
	if cfg.runCmd != nil {
		return cfg.runCmd(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (a *Adapter) Name() string { return Name }

// Engine reports the native proxy core (amneziawg has no alternate engine).
func (a *Adapter) Engine() string { return "amneziawg" }

// Start writes the initial (no-peer) config and brings the awg interface up.
// In config-only mode (AwgQuickBin == "") it just writes the config.
//
// Special case: on a freshly-bootstrapped node, main.go can only fill in the
// interface name and bin paths, every other field (PrivateKey, Address,
// H1-H4, S1-S4, Jc/Jmin/Jmax) lives in panel-side `Profile.config` and only
// arrives via the first `ApplyInbound` over mTLS. Calling `renderConfig`
// here would fail validation with "PrivateKey is required" and crash the
// agent in a loop. Detect that empty-config state and *defer* the bring-up
// until ApplyInbound supplies real values, that handler already calls
// restartInterfaceLocked which writes the config + awg-quick up and flips
// `started` to true. Caught live cycle #6 2026-05-12 on awg-VPS.
// Provisioned implements core.Provisionable: without a server key the interface
// cannot come up at all. Same condition Start defers on, kept as one expression
// so the two cannot drift apart.
// Either interface counts (t07-6): a node that serves 3.1 alone is configured.
func (a *Adapter) Provisioned() bool {
	for _, x := range a.both() {
		x.mu.Lock()
		has := x.cfg.Inbound.PrivateKey != ""
		x.mu.Unlock()
		if has {
			return true
		}
	}
	return false
}

// Start brings up each interface that has a config (t07-6: both).
func (a *Adapter) Start(ctx context.Context) error {
	for _, x := range a.both() {
		if err := x.startOne(ctx); err != nil {
			return err
		}
	}
	return nil
}

// StartWithBindings is used when an interrupted push left a durable withdrawal.
// An omitted binding must never be brought back up from its private state,
// even if restoring an unrelated protected entry later fails.
func (a *Adapter) StartWithBindings(ctx context.Context, keep []string) error {
	allowed := make(map[string]bool, len(keep))
	for _, id := range keep {
		if id != "" {
			allowed[id] = true
		}
	}
	var startErrors []error
	for _, x := range a.both() {
		x.mu.Lock()
		start := allowed[x.inboundID]
		x.mu.Unlock()
		if start {
			if err := x.startOne(ctx); err != nil {
				startErrors = append(startErrors, err)
			}
			continue
		}
		if err := x.idleOne(ctx); err != nil {
			// The stored withdrawal remains pending. Start the management
			// server so the panel can retry once the device is available.
			x.logger.Warn("amneziawg startup withdrawal pending", "err", err)
		}
	}
	return errors.Join(startErrors...)
}

func (a *Adapter) startOne(ctx context.Context) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	if a.deviceLeaseMismatch {
		return ErrMultiDeviceUnconfirmed
	}
	if a.deviceLaunch != nil && a.cfg.Inbound.PrivateKey != "" {
		if a.inboundUnconfirmed || a.inboundID != a.deviceLaunch.binding {
			return ErrMultiDeviceUnconfirmed
		}
		return a.launchClosed(ctx, func() error { return a.startConfigured(ctx) })
	}
	if a.deviceLeaseBinding != "" && a.cfg.Inbound.PrivateKey != "" {
		l := a.deviceLeases
		if l == nil || !l.ready || len(l.owners) != 0 || l.fence.Check(ctx, l.iface, []DeviceFenceLease{}) != nil {
			return ErrMultiDeviceUnconfirmed
		}
	}

	return a.startConfigured(ctx)
}

func (a *Adapter) startConfigured(ctx context.Context) error {
	a.mu.Lock()
	if a.cfg.Inbound.PrivateKey == "" {
		iface := a.cfg.Inbound.Interface
		retiring := a.retiredConfigDigest != ""
		a.mu.Unlock()
		if retiring {
			// A previous agent may have stopped between saving the disabled
			// state and bringing the interface down. Keep the management API
			// available for a fresh push if the on-disk evidence is ambiguous.
			if err := a.finishRetirement(ctx); err != nil {
				a.logger.Warn("amneziawg retirement pending", "interface", iface, "err", err)
			}
			return nil
		}
		a.logger.Info("amneziawg adapter deferred, awaiting first ApplyInbound from panel",
			"interface", iface)
		return nil
	}
	inbound := a.cfg.Inbound
	peers := a.sortedConfiguredPeersLocked()
	if !a.validPeerRetirements(inbound, peers) {
		a.mu.Unlock()
		return errPeerRetirementUnconfirmed
	}
	pendingDeviceWithdrawals := a.pendingDeviceWithdrawalsLocked()
	// A terminal account fence prevents new grants, but the running interface
	// may still hold its old peers until the pending removal is synchronized.
	pendingWithdrawals := pendingDeviceWithdrawals
	for id, pending := range a.removalPending {
		if pending && a.multiBlocked[id] {
			pendingWithdrawals = append(pendingWithdrawals, id)
		}
	}
	managed := a.cfg.AwgQuickBin != ""
	a.mu.Unlock()

	if len(a.peerRetirements) != 0 {
		if !managed || a.cfg.AwgBin == "" || a.verifyPeerDeviceBound(inbound, peers, true, true, a.retirementPeerTables(inbound)...) != nil {
			return errPeerRetirementUnconfirmed
		}
	}
	var err error
	if len(pendingWithdrawals) != 0 {
		// This also covers a retry in the same process after a failed save.
		if err := a.saveState(); err != nil {
			return err
		}
		err = a.writeWithdrawalConfig(inbound, peers)
		if len(pendingDeviceWithdrawals) != 0 && errors.Is(err, ErrDevicePSK) && !a.onlyPendingRemovals() {
			peers = a.discardUnconfirmedReplacements(pendingDeviceWithdrawals)
			if err := a.saveState(); err != nil {
				return err
			}
			err = a.writeWithdrawalConfig(inbound, peers)
		}
	} else {
		err = a.writeConfigSnapshot(inbound, peers)
	}
	if err != nil {
		return err
	}

	alreadyUp := false
	if managed {
		// The sweep only before an up that will run the hooks: an interface
		// still up from the last agent answers "already exists" below and runs
		// no PostUp, so sweeping it would take its live rules away for good.
		if !interfaceExists(inbound.Interface) {
			if err := a.sweepChain(ctx, inbound.Interface, inbound.Chain); err != nil {
				return err
			}
		}
		if out, err := a.cfg.command(ctx, a.cfg.AwgQuickBin, "up", inbound.Interface); err != nil {
			// awg-quick up is idempotent-ish, failing because the iface is
			// already up is fine. Anything else is a real error.
			if a.deviceLaunch != nil || !strings.Contains(strings.ToLower(string(out)), "already exists") {
				return awgCommandError("awg-quick up", err)
			}
			alreadyUp = true
		}
		// An agent restart after the update is where an interface still up from
		// the old config meets the new agent first: "already exists" above, no
		// hooks run, the wide rule stays unless taken here.
		a.dropLegacyMasquerade(ctx, inbound.Interface)
	}
	if len(pendingWithdrawals) != 0 || alreadyUp && slices.ContainsFunc(peers, func(peer Peer) bool { return peer.PSKSHA256 != "" }) {
		// An already-up interface still has the old roster after an agent crash.
		if err := a.syncDeviceWithdrawal(ctx, inbound.Interface); err != nil {
			return err
		}
		for _, id := range pendingWithdrawals {
			if err := a.confirmRemoval(id); err != nil {
				return err
			}
		}
	}

	if err := a.restorePeerRetirements(ctx, inbound, peers); err != nil {
		return err
	}
	a.setStarted(true)
	a.logger.Info("amneziawg adapter started",
		"interface", inbound.Interface,
		"managed", managed)
	return nil
}

// Idle implements core.Idler: no AmneziaWG inbound in the last push. Takes the
// users' interface down and forgets the server key (what Provisioned reads),
// so the same inbound pushed again is a key change and brings the interface
// back up. Peers stay in memory for that moment. A cascade leg's awg-l<n>
// tunnel is the chain's, not this adapter's, and is not touched. Both
// interfaces (t07-6).
func (a *Adapter) Idle(ctx context.Context) error {
	var failures []error
	for _, x := range a.both() {
		if err := x.idleOne(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// RetainInbounds implements core.InboundReconciler (t07-6): an interface
// whose binding the push no longer carries goes down, the other stays. The
// server calls Idle only when the push names no AmneziaWG inbound at all, so
// without this a node moved from 1.x and 3.1 to 3.1 alone would keep serving
// the 1.x interface to its old users.
var _ core.InboundReconciler = (*Adapter)(nil)

func (a *Adapter) RetainInbounds(keep []string) error {
	var failures []error
	kept := make(map[string]bool, len(keep))
	for _, id := range keep {
		kept[id] = true
	}
	for _, x := range a.both() {
		x.mu.Lock()
		id := x.inboundID
		retired := x.cfg.Inbound.PrivateKey == "" && x.retiredConfigDigest != ""
		// A failed managed launch can have created a link and file before
		// rolling back the inbound ID. Require proven cleanup for that slot.
		pending := x.deviceLaunch != nil && x.pendingBinding != ""
		if !pending && (id == "" && !retired || kept[id]) {
			x.mu.Unlock()
			continue
		}
		x.mu.Unlock()
		if err := x.idleOne(context.Background()); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (a *Adapter) idleOne(ctx context.Context) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	return a.finishRetirement(ctx)
}

// finishRetirement runs with restartMu held throughout the disk and device operations.
func (a *Adapter) finishRetirement(ctx context.Context) error {
	if a.deviceLaunch != nil && a.deviceLaunch.gate == nil && !deviceLinkAbsent(a.cfg.Inbound.Interface) {
		return ErrMultiDeviceUnconfirmed
	}
	if err := a.closeDeviceLeases(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	if a.cfg.Inbound.PrivateKey == "" && !a.started && a.retiredConfigDigest == "" {
		a.mu.Unlock()
		return a.reconcileRetiredPeer("", false)
	}
	if err := a.stageRetirementLocked(); err != nil {
		a.mu.Unlock()
		return err
	}
	managed := a.cfg.AwgQuickBin != ""
	iface := a.cfg.Inbound.Interface
	a.mu.Unlock()
	if a.deviceLaunch != nil {
		if err := a.stopManagedLink(ctx); err != nil {
			return err
		}
	} else if managed && !peerInterfaceAbsent(iface) {
		if _, err := a.cfg.command(ctx, a.cfg.AwgQuickBin, "down", iface); err != nil {
			a.logger.Warn("awg-quick down returned non-zero (often safe)", "err", awgCommandError("awg-quick down", err))
		}
	}
	if err := a.reconcileRetiredPeer("", false); err != nil {
		return err
	}
	a.logger.Info("amneziawg: no inbound in the last push, interface down", "interface", iface)
	return nil
}

// Stop tears both interfaces down. Safe to call multiple times.
func (a *Adapter) Stop(ctx context.Context) error {
	// Losing one link must not leave its sibling serving on shutdown.
	var failures []error
	for _, x := range a.both() {
		// A 3.1 interface this node never had is not taken down: there is
		// nothing to take, and awg-quick would only complain about it.
		if x != a && x.deviceLaunch == nil && !x.inUse() {
			continue
		}
		if err := x.stopOne(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// inUse: the interface has a config or came up.
func (a *Adapter) inUse() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.started || a.cfg.Inbound.PrivateKey != ""
}

func (a *Adapter) stopOne(ctx context.Context) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	if v := a.deviceLaunch; v != nil {
		if v.gate == nil {
			if v.lost || !deviceLinkAbsent(a.cfg.Inbound.Interface) {
				return ErrMultiDeviceUnconfirmed
			}
			return nil
		}
		if err := a.closeDeviceLeases(ctx); err != nil {
			v.lost = true
			return errors.Join(err, v.release())
		}
		return a.stopManagedLink(ctx)
	}
	if err := a.closeDeviceLeases(ctx); err != nil {
		return err
	}

	a.mu.Lock()
	a.started = false
	managed := a.cfg.AwgQuickBin != ""
	iface := a.cfg.Inbound.Interface
	a.mu.Unlock()

	if !managed {
		return nil
	}
	if _, err := a.cfg.command(ctx, a.cfg.AwgQuickBin, "down", iface); err != nil {
		// "iface not running" is expected on a clean stop after a failed start
		a.logger.Warn("awg-quick down returned non-zero (often safe)", "err", awgCommandError("awg-quick down", err))
	}
	return nil
}

// setStarted flips the started flag under mu. Helper so the IO paths (which run
// without mu held) can record readiness without re-deriving the lock dance.
func (a *Adapter) setStarted(v bool) {
	a.mu.Lock()
	a.started = v
	a.mu.Unlock()
}

// AddUser registers / updates a peer. No-op for users without amneziawg
// credentials. Idempotent.
func (a *Adapter) AddUser(user core.User) error {
	if err := a.addPeer(user); err != nil {
		return err
	}
	if a.v3 == nil {
		return nil
	}
	// t07-6: the same key on the 3.1 interface, at the user's 3.1 address. A
	// user without one (no 3.1 profile reaches them) leaves that interface.
	if user.AmneziaWGPublicKey == "" || user.AmneziaWGAllowedIP3 == "" {
		return a.v3.RemoveUser(user.UserID)
	}
	on3 := user
	on3.AmneziaWGAllowedIP, on3.AmneziaWGAllowedIP3 = user.AmneziaWGAllowedIP3, ""
	return a.v3.addPeer(on3)
}

func (a *Adapter) addPeer(user core.User) error {
	if user.AmneziaWGPublicKey == "" || user.AmneziaWGAllowedIP == "" {
		return nil
	}
	desired := Peer{
		PublicKey: user.AmneziaWGPublicKey,
		AllowedIP: ensureCIDR(user.AmneziaWGAllowedIP),
	}
	// Checked before it is kept. Р В РЎСџ-3, 22.10: a peer the render refuses sat in
	// the map, and every later render of the interface failed on it: nobody
	// added, nobody removed, the config frozen until the agent restarted. Now
	// it is this call that fails, and only it.
	if err := validatePeer(desired); err != nil {
		return fmt.Errorf("amneziawg AddUser %s: %w", user.UserID, err)
	}

	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	if _, pending := a.peerRetirements[user.UserID]; pending || a.peerRetirementConflictLocked(user.UserID, desired) {
		a.mu.Unlock()
		return errPeerRetirementUnconfirmed
	}
	if _, versioned := a.multiVersions[user.UserID]; versioned || a.requiresDeviceLease() {
		a.mu.Unlock()
		return ErrMultiDeviceConflict
	}
	if existing, ok := a.peers[user.UserID]; ok && existing == desired {
		if err := peerConflict(a.allPeersLocked(), user.UserID, desired); err != nil {
			a.mu.Unlock()
			return err
		}
		a.mu.Unlock()
		return nil // no change, no IO
	}
	if err := peerConflict(a.allPeersLocked(), user.UserID, desired); err != nil {
		a.mu.Unlock()
		return err
	}
	a.peers[user.UserID] = desired
	// A 3.1 interface whose inbound has not arrived (or failed) has no file to
	// write the peer into; it is remembered, and the bring-up renders it.
	if a.v3 == nil && a.cfg.Inbound.Interface == V3Interface && a.cfg.Inbound.PrivateKey == "" {
		a.mu.Unlock()
		return nil
	}
	inbound, peers := a.cfg.Inbound, a.sortedConfiguredPeersLocked()
	a.mu.Unlock()
	return a.syncFromSnapshot(context.Background(), inbound, peers)
}

// RemoveUser drops the peer and reloads the interface, on both (t07-6).
// Idempotent.
func (a *Adapter) RemoveUser(userID string) error {
	if a.v3 != nil {
		if err := a.v3.RemoveUser(userID); err != nil {
			return err
		}
	}
	return a.removeOne(userID)
}

// AddUserOn implements core.ScopedUserAdder (A-022): the user's peer goes on
// the interfaces whose inbound the panel names, and off the other. One
// interface per generation, so a 1.x and a 3.1 inbound are scoped apart.
func (a *Adapter) AddUserOn(user core.User, inboundIDs []string) error {
	named := make(map[string]bool, len(inboundIDs))
	for _, id := range inboundIDs {
		named[id] = true
	}
	a.mu.Lock()
	id1 := a.inboundID
	a.mu.Unlock()
	scoped := user
	if !named[id1] {
		if err := a.removeOne(user.UserID); err != nil {
			return err
		}
		scoped.AmneziaWGAllowedIP = "" // addPeer then leaves this interface alone
	}
	if a.v3 != nil {
		a.v3.mu.Lock()
		id3 := a.v3.inboundID
		a.v3.mu.Unlock()
		if !named[id3] {
			scoped.AmneziaWGAllowedIP3 = "" // AddUser takes it off the 3.1 interface
		}
	}
	return a.AddUser(scoped)
}

// removeOne drops the peer from this interface alone.
func (a *Adapter) removeOne(userID string) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	if err := a.closeDeviceOwner(userID); err != nil {
		return err
	}
	a.mu.Lock()
	if _, pending := a.peerRetirements[userID]; pending {
		a.mu.Unlock()
		_, err := a.reconcilePeerLocked(core.User{UserID: userID}, nil, true, false)
		return err
	}
	_, legacy := a.peers[userID]
	if a.cfg.Inbound.PrivateKey == "" && (a.retiredConfigDigest != "" || a.cfg.MultiDevice && !legacy) {
		a.mu.Unlock()
		return a.reconcileRetiredPeer(userID, false)
	}
	blocked := a.blockDevicesLocked(userID)
	if !legacy && !blocked && !a.removalPending[userID] {
		a.mu.Unlock()
		return nil
	}
	delete(a.peers, userID)
	if a.v3 == nil && a.cfg.Inbound.Interface == V3Interface && a.cfg.Inbound.PrivateKey == "" {
		a.mu.Unlock()
		return nil
	}
	a.removalPending[userID] = true
	inbound := a.cfg.Inbound
	peers := a.sortedConfiguredPeersLocked()
	a.mu.Unlock()
	if err := a.writeWithdrawalConfig(inbound, peers); err != nil {
		return err
	}
	if err := a.syncWrittenConfig(context.Background(), inbound, peers, true); err != nil {
		return err
	}
	return a.confirmRemoval(userID)
}

// GetStats parses `awg show <iface> dump` and maps per-peer RX/TX counters
// back to user IDs via the tracked peers.
//
// Kernel counters are CUMULATIVE for the lifetime of the interface, but the
// panel's stats cron treats every adapter's per-user bytes as a delta since
// the last poll (xray meets that contract with `statsquery -reset`). So this
// adapter snapshots the cumulative values (a.lastStats) and emits the per-poll
// DELTA. Without this, the cron re-added each peer's entire lifetime total on
// every tick, endless phantom traffic that drained user quotas (the runaway
// AWG accounting bug, 2026-06-11).
//
// Two edge cases are handled so we never emit a spurious spike:
//   - First sight of a peer (fresh agent start, or peer just added): record the
//     baseline, report zero. An agent restart that leaves the interface up
//     would otherwise re-bill the whole lifetime.
//   - Counter goes backwards (interface bounced via systemctl restart /
//     awg-quick down-up zeroes kernel counters): restart the delta from the
//     current value instead of emitting a negative.
//
// In config-only mode (no AwgBin) returns zero counters per user without
// shelling out, mirroring the old stub behaviour for dev environments
// without amneziawg installed.
func (a *Adapter) GetStats() (*core.Stats, error) {
	st, err := a.statsOne()
	if err != nil || a.v3 == nil || !a.v3.inUse() {
		return st, err
	}
	// t07-6: a user on both interfaces is one user; the panel bills the sum.
	st3, err := a.v3.statsOne()
	if err != nil {
		return st, nil
	}
	return mergeStats(st, st3), nil
}

func mergeStats(a, b *core.Stats) *core.Stats {
	// One interface silent: the other's deltas stand, and the silent one's
	// are kept by its own snapshot for its next answer. Both silent: no data.
	out := &core.Stats{
		TotalBytesIn:  a.TotalBytesIn + b.TotalBytesIn,
		TotalBytesOut: a.TotalBytesOut + b.TotalBytesOut,
		NoData:        a.NoData && b.NoData,
	}
	at := make(map[string]int, len(a.Users))
	for _, u := range a.Users {
		at[u.UserID] = len(out.Users)
		out.Users = append(out.Users, u)
	}
	for _, u := range b.Users {
		if i, ok := at[u.UserID]; ok {
			out.Users[i].BytesIn += u.BytesIn
			out.Users[i].BytesOut += u.BytesOut
			continue
		}
		out.Users = append(out.Users, u)
	}
	return out
}

func (a *Adapter) statsOne() (*core.Stats, error) {
	a.statsMu.Lock()
	defer a.statsMu.Unlock()
	// AWG#10 - read what we need under mu, then release it for the `awg show`
	// fork so a slow/hung dump no longer blocks AddUser/RemoveUser. The delta
	// accounting below re-acquires mu and runs verbatim (E4 contract preserved).
	a.mu.Lock()
	configOnly := a.cfg.AwgBin == ""
	iface := a.cfg.Inbound.Interface
	if configOnly {
		seen := make(map[string]struct{})
		users := make([]core.UserStats, 0, len(a.peers)+len(a.multiPeers))
		for _, owned := range a.ownedPeersLocked() {
			if _, ok := seen[owned.UserID]; !ok {
				seen[owned.UserID] = struct{}{}
				users = append(users, core.UserStats{UserID: owned.UserID})
			}
		}
		a.mu.Unlock()
		return &core.Stats{Users: users}, nil
	}
	configured := a.cfg.Inbound.PrivateKey != ""
	a.mu.Unlock()

	if iface == "" {
		iface = "awg0"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := a.cfg.command(ctx, a.cfg.AwgBin, "show", iface, "dump")

	a.mu.Lock()
	defer a.mu.Unlock()

	if err != nil {
		// An interface nothing configured has nothing to count: zero counters.
		// One that is configured and did not answer is NoData (A-163), so the
		// panel does not take its silence for a poll with no traffic.
		if configured {
			return &core.Stats{NoData: true}, nil
		}
		seen := make(map[string]struct{})
		users := make([]core.UserStats, 0, len(a.peers)+len(a.multiPeers))
		for _, owned := range a.ownedPeersLocked() {
			if _, ok := seen[owned.UserID]; !ok {
				seen[owned.UserID] = struct{}{}
				users = append(users, core.UserStats{UserID: owned.UserID})
			}
		}
		return &core.Stats{Users: users}, nil
	}

	rxByPub, txByPub := parseAwgDump(string(out))

	var totalIn, totalOut int64
	usersByID := make(map[string]core.UserStats, len(a.peers)+len(a.multiPeers))
	// Rebuild the snapshot from scratch each poll so removed peers drop out and
	// a re-added peer (its kernel counter reset to 0) is treated as first-sight.
	next := make(map[string]peerCounters, len(a.peers)+len(a.multiPeers))
	for _, owned := range a.ownedPeersLocked() {
		peer := owned.Peer
		curRx := rxByPub[peer.PublicKey]
		curTx := txByPub[peer.PublicKey]
		next[peer.PublicKey] = peerCounters{rx: curRx, tx: curTx}

		var dRx, dTx int64
		if last, seen := a.lastStats[peer.PublicKey]; seen {
			if curRx >= last.rx {
				dRx = curRx - last.rx
			} else {
				dRx = curRx // interface bounced, counter reset
			}
			if curTx >= last.tx {
				dTx = curTx - last.tx
			} else {
				dTx = curTx
			}
		}
		// else: first sight, baseline recorded above, count nothing this tick.

		userStats := usersByID[owned.UserID]
		userStats.UserID = owned.UserID
		userStats.BytesIn += dRx
		userStats.BytesOut += dTx
		usersByID[owned.UserID] = userStats
		totalIn += dRx
		totalOut += dTx
	}
	a.lastStats = next
	users := make([]core.UserStats, 0, len(usersByID))
	userIDs := make([]string, 0, len(usersByID))
	for userID := range usersByID {
		userIDs = append(userIDs, userID)
	}
	sort.Strings(userIDs)
	for _, userID := range userIDs {
		users = append(users, usersByID[userID])
	}

	return &core.Stats{
		Users:         users,
		TotalBytesIn:  totalIn,
		TotalBytesOut: totalOut,
	}, nil
}

// parseAwgDump parses the TSV output of `awg show <iface> dump`. The first
// line is the interface itself; remaining lines are peers in the format:
//
//	<pubkey> <psk> <endpoint> <allowed-ips> <latest-handshake> <rx> <tx> <keepalive>
//
// Returns maps pubkeyР Р†РІР‚В РІР‚в„ўrx-bytes and pubkeyР Р†РІР‚В РІР‚в„ўtx-bytes. From the server's
// perspective: peer's "rx" is what the server received from the client
// (BytesIn for our user), peer's "tx" is what the server sent back
// (BytesOut for our user). Malformed lines are skipped silently.
func parseAwgDump(dump string) (rx, tx map[string]int64) {
	rx = make(map[string]int64)
	tx = make(map[string]int64)
	lines := strings.Split(strings.TrimSpace(dump), "\n")
	if len(lines) < 2 {
		return
	}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) < 7 {
			continue
		}
		pub := fields[0]
		var r, t int64
		if _, err := fmt.Sscanf(fields[5], "%d", &r); err != nil {
			continue
		}
		if _, err := fmt.Sscanf(fields[6], "%d", &t); err != nil {
			continue
		}
		rx[pub] = r
		tx[pub] = t
	}
	return
}

// healthProbeTTL caps how often Healthy() shells out to `awg show`.
const healthProbeTTL = 20 * time.Second

// Healthy reports whether the adapter has finished Start successfully and
// (when managed) the awg interface still exists.
//
// N3 - the probe (`awg show`) can hang on a known kernel-module bug, which
// would block the agent's healthcheck goroutine. So we cache the last probe
// result and refresh it in the BACKGROUND once stale: the request path returns
// the cached value instantly and never forks inline. The very first call
// probes synchronously so we don't report a bogus default before any data.
//
// E34, 25.09 on nl-01: the first apply's `awg-quick up` failed (hysteria held
// 443/udp), a later peer sync's systemctl fallback brought awg0 up with its
// peers, and the node still said "not running: amneziawg", because `started`
// is flipped by an apply that succeeds and nothing on the fallback path set
// it. So a CONFIGURED interface is judged by the interface itself, whatever
// the last apply returned: the probe below, not the flag, is the answer.
func (a *Adapter) Healthy() bool {
	if a.v3 == nil || !a.v3.inUse() {
		return a.healthyOne()
	}
	// t07-6: every interface the node serves has to be up. A node that serves
	// 3.1 alone is judged by that interface.
	if !a.inUse() {
		return a.v3.healthyOne()
	}
	return a.healthyOne() && a.v3.healthyOne()
}

func (a *Adapter) healthyOne() bool {
	a.mu.Lock()
	started := a.started
	configured := a.cfg.Inbound.PrivateKey != ""
	managed := a.cfg.AwgQuickBin != ""
	iface := a.cfg.Inbound.Interface
	if !started && !configured {
		a.mu.Unlock()
		return false
	}
	if !managed {
		a.mu.Unlock()
		return started
	}

	if a.healthCheckedAt.IsZero() {
		// First probe: synchronous, so the result is real before we return.
		a.mu.Unlock()
		return a.probeHealth(iface)
	}
	if time.Since(a.healthCheckedAt) >= healthProbeTTL && !a.healthProbing {
		// Stale: kick a single background refresh, return the last-known value.
		a.healthProbing = true
		go func() {
			a.probeHealth(iface)
			a.mu.Lock()
			a.healthProbing = false
			a.mu.Unlock()
		}()
	}
	res := a.healthResult
	a.mu.Unlock()
	return res
}

// probeHealth runs `awg show <iface>` and stores the result + timestamp. Bounded
// by a 2s context so a hung CLI can't wedge the caller indefinitely.
func (a *Adapter) probeHealth(iface string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := a.cfg.command(ctx, a.cfg.AwgBin, "show", iface)
	ok := err == nil
	a.mu.Lock()
	a.healthResult = ok
	a.healthCheckedAt = time.Now()
	a.mu.Unlock()
	return ok
}

// ApplyInbound parses panel-pushed AmneziaWG config, classifies the diff vs
// the live cfg.Inbound, and triggers the appropriate reload:
//   - diffNone Р Р†РІР‚В РІР‚в„ў no-op
//   - diffSyncconf (S1-S4 / Jc/Jmin/Jmax changed) Р Р†РІР‚В РІР‚в„ў rewrite + `awg syncconf`
//   - diffRestart (H1-H4 / private key / port / iface changed) Р Р†РІР‚В РІР‚в„ў rewrite +
//     `systemctl restart awg-quick@<iface>` (interface bounces all peers)
//   - diffSubnet (Address from subnet changed) Р Р†РІР‚В РІР‚в„ў reject with error when
//     peers are already allocated; admins must drain peers first
//
// Background context for the reload, the inbound HTTP request that triggered
// this may have a short deadline, but we want the interface to come back up
// even if the caller times out (matches the xray adapter pattern).
func (a *Adapter) ApplyInbound(port int, rawCfg json.RawMessage) (applyErr error) {
	var wire inboundCfgWire
	if err := json.Unmarshal(rawCfg, &wire); err != nil {
		return fmt.Errorf("amneziawg ApplyInbound: parse cfg: %w", err)
	}
	// t07-6: a 3.1 inbound is the 3.1 interface's, never this one's. The
	// interface a generation lands on is fixed, so a 1.x config cannot end up
	// on awg3 or a 3.1 one on awg0.
	is3 := a.cfg.Inbound.Interface == V3Interface && a.v3 == nil
	switch {
	case wire.AwgProtocol == 3 && a.v3 != nil:
		return a.v3.ApplyInbound(port, rawCfg)
	case wire.AwgProtocol == 3 && !is3:
		return fmt.Errorf("amneziawg ApplyInbound: a 3.1 inbound and no 3.1 interface to carry it")
	case wire.AwgProtocol != 3 && is3:
		return fmt.Errorf("amneziawg ApplyInbound: a 1.x inbound handed to the 3.1 interface")
	}

	// AWG#10 - hold restartMu across the whole apply so a concurrent AddUser
	// sync can't interleave with the interface mutation; mutate + snapshot under
	// mu, then run the reload IO without mu held. Lock order restartMu -> mu.
	a.restartMu.Lock()
	defer a.restartMu.Unlock()

	var sibling InboundConfig
	if v := a.deviceLaunch; v != nil && v.sibling != nil {
		v.pushMu.Lock()
		defer v.pushMu.Unlock()
		v.sibling.mu.Lock()
		sibling = v.sibling.cfg.Inbound
		v.sibling.mu.Unlock()
		// Retirement clears the private key before PostDown and link
		// deletion. A keyless sibling can still own routes in the kernel.
		if sibling.PrivateKey == "" && !deviceLinkAbsent(sibling.Interface) {
			return ErrMultiDeviceUnconfirmed
		}
	}
	a.mu.Lock()
	// Slice 50: prefer the panel-pushed port over install-time fallback.
	// Pre-slice-50 panel paths still work because port=0 falls through to
	// a.cfg.Inbound.ListenPort below.
	listenPort := port
	if listenPort == 0 {
		listenPort = a.cfg.Inbound.ListenPort
	}
	newInbound, err := wire.toInboundConfig(a.cfg.Inbound.Interface, listenPort)
	if err != nil {
		a.mu.Unlock()
		return fmt.Errorf("amneziawg ApplyInbound: %w", err)
	}
	// Preserve install-time PostUp/PostDown and Interface defaults, those
	// aren't in the panel wire. Interface name is install-time identity; if
	// the wire expressed a new one it'd be a separate diffRestart anyway.
	newInbound.PostUp = a.cfg.Inbound.PostUp
	newInbound.PostDown = a.cfg.Inbound.PostDown
	// And the hand-off to the chain, which is the push's userCore and not the
	// inbound's: ApplyCascade set it earlier in this same push.
	newInbound.Chain = a.cfg.Inbound.Chain
	prior, priorID := a.cfg.Inbound, a.inboundID
	if priorID != wire.InboundID {
		retry := a.pendingBinding != "" && a.pendingBinding == wire.InboundID
		if len(a.removalPending) != 0 || a.multiStateDirty || a.cfg.MultiDevice && a.inboundUnconfirmed && !retry {
			a.mu.Unlock()
			return ErrMultiDeviceUnconfirmed
		}
		for _, devices := range a.multiPeers {
			if len(devices) > 0 {
				a.mu.Unlock()
				return ErrMultiDeviceConflict
			}
		}
	}
	kind := classifyDiff(prior, newInbound)
	if len(a.peerRetirements) != 0 && (priorID != wire.InboundID || kind != diffNone || a.inboundUnconfirmed) {
		a.mu.Unlock()
		return errPeerRetirementUnconfirmed
	}
	launch := a.deviceLaunch
	if launch != nil && (!independentLeaseNetworks(newInbound, sibling) || launch.iface != newInbound.Interface || launch.binding != wire.InboundID || !launch.prepared ||
		a.deviceLeases != nil && !a.deviceLeases.ready || a.deviceLeases == nil && (prior.PrivateKey != "" || a.inboundUnconfirmed || priorID != "")) {
		a.mu.Unlock()
		return ErrMultiDeviceConflict
	}
	if a.deviceLeaseMismatch || a.deviceLeaseBinding != "" && (kind != diffNone || priorID != wire.InboundID || a.inboundUnconfirmed) {
		a.mu.Unlock()
		return ErrMultiDeviceConflict
	}
	if kind == diffSubnet && len(a.allPeersLocked()) > 0 && prior.Address != "" {
		n := len(a.allPeersLocked())
		a.mu.Unlock()
		return fmt.Errorf("amneziawg ApplyInbound: subnet change rejected, %d peer(s) already allocated; drain peers before changing subnet", n)
	}
	wasUnconfirmed := a.inboundUnconfirmed
	if wasUnconfirmed {
		kind = diffRestart
	}
	a.swapDeviceVersionsLocked(priorID, wire.InboundID)
	a.inboundID = wire.InboundID
	// A failed reload can already have written its config to disk. Keep its
	// binding out of local receipts and force a full apply on the next push.
	defer func() {
		a.mu.Lock()
		if applyErr != nil {
			// Legacy peer pushes may finish bringing up the staged geometry.
			// Revisioned grants wait for its binding to be accepted explicitly.
			a.swapDeviceVersionsLocked(wire.InboundID, priorID)
			a.inboundID = priorID
		}
		a.inboundUnconfirmed = applyErr != nil
		a.pendingBinding = ""
		if a.cfg.MultiDevice && applyErr != nil && priorID != wire.InboundID {
			a.pendingBinding = wire.InboundID
		}
		a.mu.Unlock()
		if applyErr != nil || wasUnconfirmed {
			if err := a.saveState(); err != nil {
				a.mu.Lock()
				a.inboundUnconfirmed = true
				a.mu.Unlock()
				applyErr = errors.Join(applyErr, err)
			}
		}
	}()
	if launch != nil && a.deviceLeases == nil {
		a.cfg.Inbound = newInbound
		a.mu.Unlock()
		ctx := context.Background()
		return a.launchClosed(ctx, func() error {
			return a.restartInterfaceFrom(ctx, newInbound, nil, nil)
		})
	}
	switch kind {
	case diffNone:
		a.mu.Unlock()
		a.logger.Info("amneziawg ApplyInbound: config unchanged, skipping")
		if priorID != wire.InboundID {
			return a.saveState()
		}
		return nil
	case diffSubnet:
		// Peers remembered before the interface ever had an address (a 3.1
		// user pushed ahead of its inbound, t07-6) hold addresses from THIS
		// subnet: nothing to re-allocate, the first bring-up takes them.
		// No peers: subnet change is safe and only needs a full restart to
		// re-attach the new IP to the interface.
		a.cfg.Inbound = newInbound
		inbound := a.cfg.Inbound
		peers := a.sortedConfiguredPeersLocked()
		a.mu.Unlock()
		a.logger.Info("amneziawg ApplyInbound: subnet change with no peers, restarting interface",
			"address", newInbound.Address)
		return a.restartInterfaceFrom(context.Background(), inbound, peers, nil)
	case diffSyncconf:
		a.cfg.Inbound = newInbound
		inbound := a.cfg.Inbound
		peers := a.sortedConfiguredPeersLocked()
		a.mu.Unlock()
		a.logger.Info("amneziawg ApplyInbound: syncconf-eligible change", "iface", newInbound.Interface)
		return a.syncFromSnapshot(context.Background(), inbound, peers)
	case diffRestart:
		a.cfg.Inbound = newInbound
		inbound := a.cfg.Inbound
		peers := a.sortedConfiguredPeersLocked()
		a.mu.Unlock()
		a.logger.Info("amneziawg ApplyInbound: interface-level change, full restart",
			"iface", newInbound.Interface)
		return a.restartInterfaceFrom(context.Background(), inbound, peers, nil)
	default:
		a.mu.Unlock()
		return fmt.Errorf("amneziawg ApplyInbound: unknown diffKind %d", kind)
	}
}

// restartInterfaceFrom writes the given config snapshot and bounces the
// interface via awg-quick down/up. Used for changes that syncconf can't apply
// (H1-H4, keys, listen port) and for a changed hand-off to the chain. Caller
// MUST hold restartMu and MUST NOT hold mu (the awg-quick forks run lock-free;
// readiness is flipped via setStarted).
//
// DOWN BEFORE WRITE (t07-wire). `awg-quick down` runs the PostDown of the file
// on disk, and that has to be the file the interface came up with: written
// first, a changed hand-off would have the old TPROXY rules deleted by lines
// that name the new mark, which fail, and the old rules would stay, steering
// users at a mark nothing routes. Rendered before the down all the same, so a
// config that does not render never takes a running interface down.
//
// Before the up, the hand-off's lines are swept (sweepChainTProxy): an earlier
// up that failed half way leaves them behind with no PostDown ever run.
// `also` is a second hand-off to sweep, the one being replaced.
//
// In config-only mode (AwgQuickBin == "") we just rewrite the file and skip
// the actual bounce, that's what the unit tests rely on, and what dev
// machines without amneziawg installed need.
func (a *Adapter) restartInterfaceFrom(parent context.Context, inbound InboundConfig, peers []Peer, also *ChainTProxy) error {
	blob, err := a.renderConfig(inbound, peers)
	if err != nil {
		return fmt.Errorf("render amneziawg config: %w", err)
	}
	return a.restartInterfaceWithConfig(parent, inbound, blob, also)
}

func (a *Adapter) restartInterfaceWithConfig(parent context.Context, inbound InboundConfig, blob string, also *ChainTProxy) error {
	if a.cfg.AwgQuickBin == "" {
		if err := writeConfig(a.cfg.ConfigPath, blob); err != nil {
			return err
		}
		if err := a.saveState(); err != nil {
			return err
		}
		a.logger.Info("amneziawg restart skipped (config-only mode)")
		a.setStarted(true)
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()

	if a.deviceLaunch == nil {
		if _, err := a.cfg.command(ctx, a.cfg.AwgQuickBin, "down", inbound.Interface); err != nil {
			// "iface not running" is fine, we're about to bring it up.
			a.logger.Warn("awg-quick down returned non-zero (often safe)",
				"err", awgCommandError("awg-quick down", err))
		}
	}
	if err := writeConfig(a.cfg.ConfigPath, blob); err != nil {
		return err
	}
	if err := a.saveState(); err != nil {
		return err
	}
	for _, t := range []*ChainTProxy{also, inbound.Chain} {
		if err := a.sweepChain(ctx, inbound.Interface, t); err != nil {
			return err
		}
	}
	if _, err := a.cfg.command(ctx, a.cfg.AwgQuickBin, "up", inbound.Interface); err != nil {
		return awgCommandError("awg-quick up", err)
	}
	a.logChain(ctx, inbound.Interface, inbound.Chain)
	// Mark started so Healthy() returns true and main.go's heartbeat sees
	// a ready adapter after the first ApplyInbound on a freshly-bootstrapped
	// node (Start() returned early because PrivateKey was empty), and drop the
	// cached probe so it is asked afresh.
	a.interfaceChanged()
	a.dropLegacyMasquerade(ctx, inbound.Interface)
	a.logger.Info("amneziawg interface bounced", "iface", inbound.Interface)
	return nil
}

// syncConfigState reloads the currently desired roster under restartMu.
func (a *Adapter) syncConfigState(ctx context.Context) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	inbound, peers := a.cfg.Inbound, a.sortedConfiguredPeersLocked()
	a.mu.Unlock()
	return a.syncFromSnapshot(ctx, inbound, peers)
}

// syncFromSnapshot writes the given config snapshot and (when managed) reloads
// the running interface via `awg syncconf`, falling back to `systemctl restart
// awg-quick@<iface>` on failure or timeout. Caller MUST hold restartMu and MUST
// NOT hold mu.
func (a *Adapter) syncFromSnapshot(ctx context.Context, inbound InboundConfig, peers []Peer) error {
	return a.syncFromSnapshotWithState(ctx, inbound, peers, true)
}

func (a *Adapter) syncFromSnapshotWithoutState(ctx context.Context, inbound InboundConfig, peers []Peer) error {
	return a.syncFromSnapshotWithState(ctx, inbound, peers, false)
}

func (a *Adapter) syncFromSnapshotWithState(ctx context.Context, inbound InboundConfig, peers []Peer, persistState bool) error {
	if err := a.writeConfigOnly(inbound, peers); err != nil {
		return err
	}
	return a.syncWrittenConfig(ctx, inbound, peers, persistState)
}

func (a *Adapter) syncWrittenConfig(ctx context.Context, inbound InboundConfig, peers []Peer, persistState bool) error {
	if persistState {
		if err := a.saveState(); err != nil {
			return err
		}
	}

	if a.cfg.AwgQuickBin == "" {
		a.logger.Info("amneziawg config written (config-only mode)", "peers", len(peers))
		return nil
	}

	if err := a.syncconf(ctx, inbound.Interface); err != nil {
		if a.requiresDeviceLease() || len(a.peerRetirements) != 0 {
			// A device fence or pending retirement prohibits a fallback bounce.
			return err
		}
		a.logger.Warn("awg syncconf failed; falling back to systemctl restart", "err", err)
		if err := a.restartViaSystemctl(ctx, inbound.Interface); err != nil {
			return err
		}
		// The fallback brought the interface up: that is a running core, and
		// the next healthcheck asks the interface afresh (E34).
		a.interfaceChanged()
		a.dropLegacyMasquerade(ctx, inbound.Interface)
		return nil
	}
	a.interfaceChanged()
	a.dropLegacyMasquerade(ctx, inbound.Interface)
	a.logger.Info("amneziawg synced", "peers", len(peers))
	return nil
}

// ApplyCascade implements core.CascadeReceiver: the hand-off of this node's
// users to the chain, t07-wire. The payload is userCore.tproxy of the push
// (dto.ChainUserCoreTProxy), and the server gives it to this adapter only when
// the chain is in force and names amneziawg; every other push says nil.
//
// nil takes the TPROXY rules away: the interface's users go out through the
// host again, which is what a node that is no entry does. A hand-off does
// NOT arrive as nil by mistake: the server refuses a userCore whose engine is
// amneziawg without tproxy and then tells no adapter anything (dto.Payload).
//
// The rules live in the interface's PostUp/PostDown, so every later bounce
// draws them; a change on a running interface is swapped in place with the
// same lines (swapChainLive), because a bounce drops every peer's session.
// Only on a real change: a push that repeats the hand-off is a no-op. With no
// inbound yet the hand-off is only remembered; ApplyInbound of the same push
// brings the interface up with it.
//
// One interface today, the 1.x one this adapter carries; a 3.1 interface gets
// its own hand-off (own mark) when the adapter learns to carry it.
var _ core.CascadeReceiver = (*Adapter)(nil)

// t07-6b: the payload carries the 3.1 interface's hand-off beside the 1.x one
// (`tproxy3`, its own mark), and each goes to its own interface. Both are
// read and checked before either is applied, so a bad half changes nothing.
func (a *Adapter) ApplyCascade(raw json.RawMessage) error {
	var next1, next3 *ChainTProxy
	if len(raw) > 0 && string(raw) != "null" {
		var wire struct {
			Port    int    `json:"port"`
			Mark    uint32 `json:"mark"`
			TProxy3 *struct {
				Port int    `json:"port"`
				Mark uint32 `json:"mark"`
			} `json:"tproxy3"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			return fmt.Errorf("amneziawg ApplyCascade: %w", err)
		}
		if wire.Port != 0 || wire.Mark != 0 {
			t := ChainTProxy{Port: wire.Port, Mark: wire.Mark}
			if err := t.validate(); err != nil {
				return fmt.Errorf("amneziawg ApplyCascade: %w", err)
			}
			next1 = &t
		}
		if wire.TProxy3 != nil {
			t := ChainTProxy{Port: wire.TProxy3.Port, Mark: wire.TProxy3.Mark}
			if err := t.validate(); err != nil {
				return fmt.Errorf("amneziawg ApplyCascade, 3.1 interface: %w", err)
			}
			if next1 != nil && next1.Mark == t.Mark {
				// One mark is one ip rule: the PostDown of either interface
				// would take the other's away.
				return fmt.Errorf("amneziawg ApplyCascade: both interfaces are handed mark 0x%x", t.Mark)
			}
			next3 = &t
		}
		if next1 == nil && next3 == nil {
			return fmt.Errorf("amneziawg ApplyCascade: a hand-off with neither interface in it")
		}
	}
	if a.v3 == nil {
		if next3 != nil {
			return fmt.Errorf("amneziawg ApplyCascade: a 3.1 hand-off and no 3.1 interface to carry it")
		}
		return a.applyCascadeOne(next1)
	}
	if err := a.applyCascadeOne(next1); err != nil {
		return err
	}
	return a.v3.applyCascadeOne(next3)
}

func (a *Adapter) applyCascadeOne(next *ChainTProxy) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()

	a.mu.Lock()
	prev := a.cfg.Inbound.Chain
	if chainEqual(prev, next) {
		a.mu.Unlock()
		return nil
	}
	if a.requiresDeviceLease() {
		a.mu.Unlock()
		return ErrMultiDeviceConflict
	}
	if a.cfg.Inbound.PrivateKey == "" {
		a.cfg.Inbound.Chain = next
		iface := a.cfg.Inbound.Interface
		a.mu.Unlock()
		a.logger.Info("amneziawg ApplyCascade: hand-off to the chain remembered, no interface yet",
			"interface", iface, "chain", next != nil)
		return nil
	}
	inbound := a.cfg.Inbound
	inbound.Chain = next
	peers := a.sortedConfiguredPeersLocked()
	// Rendered before it is stored: a hand-off the renderer refuses must not
	// become what the next ApplyInbound renders against.
	blob, err := a.renderConfig(inbound, peers)
	if err != nil {
		a.mu.Unlock()
		return fmt.Errorf("amneziawg ApplyCascade: render: %w", err)
	}
	a.cfg.Inbound.Chain = next
	a.mu.Unlock()

	// Not bounced while the interface is up. Stand run on se-02, 26.09: a bounce
	// drops every peer's session, and a client only notices after ~15 s without
	// an answer and handshakes again; three runs of four had a client with no
	// traffic three seconds after the hand-off changed. So the rules are swapped
	// in place, and the file on disk takes the new hooks for the next bounce.
	//
	// A swap that fails is UNDONE, not bounced: the new rules go in before the
	// old ones come out, so taking the new ones away again leaves the interface
	// exactly as it ran, and the push reports the failure. A bounce here would
	// run a PostDown whose first lines name rules that never came up, and
	// awg-quick stops at the first failing hook, leaving the FORWARD and NAT
	// rules behind to be doubled by the up.
	if a.cfg.AwgQuickBin != "" && interfaceExists(inbound.Interface) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := a.swapChainLive(ctx, inbound.Interface, prev, next); err != nil {
			a.undoSwap(ctx, inbound.Interface, prev, next)
			a.mu.Lock()
			a.cfg.Inbound.Chain = prev
			a.mu.Unlock()
			return fmt.Errorf("amneziawg ApplyCascade: %w; the interface keeps the hand-off it had", err)
		}
		if err := writeConfig(a.cfg.ConfigPath, blob); err != nil {
			return err
		}
		a.saveState()
		a.logger.Info("amneziawg ApplyCascade: hand-off to the chain changed in place, no bounce",
			"interface", inbound.Interface, "chain", next != nil)
		a.logChain(ctx, inbound.Interface, next)
		return nil
	}
	a.logger.Info("amneziawg ApplyCascade: hand-off to the chain changed, bringing the interface up with it",
		"interface", inbound.Interface, "chain", next != nil)
	return a.restartInterfaceWithConfig(context.Background(), inbound, blob, prev)
}

// swapChainLive moves a running interface from one hand-off to another with
// the hooks' own lines, run directly, and BY LINE: what both sets hold stays
// as it is (the RETURN for local traffic is the same line for every mark, and
// so are the ip rule and route of an unchanged mark), what only the new set
// holds goes in, then what only the old set holds comes out. New before old
// leaves no moment with the interface's packets steered nowhere and routed
// out of the host instead.
//
// Before the new lines go in, their own residue is swept (an up that failed
// half way leaves exactly these); lines the old set holds are never swept,
// or their rules would lose them while still in use.
func (a *Adapter) swapChainLive(ctx context.Context, iface string, prev, next *ChainTProxy) error {
	prevUp, prevDown, err := hookLines(prev)
	if err != nil {
		return err
	}
	nextUp, nextDown, err := hookLines(next)
	if err != nil {
		return err
	}
	if err := a.sweepLines(ctx, iface, without(nextDown, prevDown)); err != nil {
		return err
	}
	for _, l := range without(nextUp, prevUp) {
		argv := strings.Fields(forInterface(l, iface))
		if out, err := a.cfg.command(ctx, argv[0], argv[1:]...); err != nil {
			return fmt.Errorf("%s: %w (%s)", strings.Join(argv, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return a.sweepLines(ctx, iface, without(prevDown, nextDown))
}

// undoSwap takes away what a failed swapChainLive may have added: the lines
// only the new set holds. Their PostDown mirror is exactly that set, and
// sweeping it is quiet for a line that never went in.
func (a *Adapter) undoSwap(ctx context.Context, iface string, prev, next *ChainTProxy) {
	_, prevDown, err1 := hookLines(prev)
	_, nextDown, err2 := hookLines(next)
	if err1 != nil || err2 != nil {
		return
	}
	if err := a.sweepLines(ctx, iface, without(nextDown, prevDown)); err != nil {
		a.logger.Error("amneziawg: undoing a failed hand-off swap", "interface", iface, "err", err)
	}
}

// hookLines is a hand-off's PostUp and PostDown, none for nil.
func hookLines(t *ChainTProxy) (up, down []string, err error) {
	if t == nil {
		return nil, nil, nil
	}
	return chainTProxyHooks(*t)
}

// without is `lines` less every line `other` also holds, in order.
func without(lines, other []string) []string {
	skip := make(map[string]bool, len(other))
	for _, l := range other {
		skip[l] = true
	}
	var out []string
	for _, l := range lines {
		if !skip[l] {
			out = append(out, l)
		}
	}
	return out
}

func (a *Adapter) sweepLines(ctx context.Context, iface string, down []string) error {
	return sweepChainTProxy(iface, down, func(argv []string) error {
		_, err := a.cfg.command(ctx, argv[0], argv[1:]...)
		return err
	})
}

func chainEqual(a, b *ChainTProxy) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// sweepChain runs sweepChainTProxy for one hand-off on this interface, with
// the adapter's runner. Nil or config-only mode sweeps nothing.
func (a *Adapter) sweepChain(ctx context.Context, iface string, t *ChainTProxy) error {
	if t == nil || a.cfg.AwgQuickBin == "" {
		return nil
	}
	_, down, err := chainTProxyHooks(*t)
	if err != nil {
		return err
	}
	return a.sweepLines(ctx, iface, down)
}

// logChain says in the journal what the kernel holds for the hand-off after an
// up: the TPROXY rules on this interface and the ip rule of its mark, read
// back from iptables and ip, not echoed from the config. The line the stand
// greps for; a hand-off whose rules did not come up reads "rules: 0".
func (a *Adapter) logChain(ctx context.Context, iface string, t *ChainTProxy) {
	if t == nil {
		return
	}
	mark := fmt.Sprintf("0x%x", t.Mark)
	var rules []string
	if out, err := a.cfg.command(ctx, "iptables", "-t", "mangle", "-S", "PREROUTING"); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			if strings.Contains(l, "-i "+iface+" ") {
				rules = append(rules, strings.TrimSpace(l))
			}
		}
	}
	// E50: the accept ahead of the host firewall, read back the same way. The
	// stand greps for it on a node with ufw: without it every steered packet
	// dies in INPUT.
	var input []string
	if out, err := a.cfg.command(ctx, "iptables", "-S", "INPUT"); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			if strings.Contains(l, "-i "+iface+" ") && strings.Contains(l, "--mark "+mark) {
				input = append(input, strings.TrimSpace(l))
			}
		}
	}
	var iprule []string
	if out, err := a.cfg.command(ctx, "ip", "rule", "show", "fwmark", mark); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				iprule = append(iprule, l)
			}
		}
	}
	a.logger.Info("amneziawg: hand-off to the chain in force",
		"interface", iface, "tproxyPort", t.Port, "mark", mark,
		"rules", len(rules), "iptables", strings.Join(rules, " | "),
		"input", strings.Join(input, " | "),
		"ipRule", strings.Join(iprule, " | "))
}

// interfaceExists: whether the kernel has a link by this name. A variable so
// the tests can say.
var interfaceExists = func(iface string) bool {
	_, err := os.Stat("/sys/class/net/" + iface)
	return err == nil
}

// interfaceChanged: the interface was just brought up or reloaded. Marks the
// adapter started and drops the cached probe, so the next Healthy asks
// `awg show` now instead of repeating what it saw before the change.
func (a *Adapter) interfaceChanged() {
	a.mu.Lock()
	a.started = true
	a.healthCheckedAt = time.Time{}
	a.mu.Unlock()
}

// legacyDropAttempts bounds the loop below: each `iptables -D` removes one
// copy, and an interface bounced with a failing PostDown can have left more.
const legacyDropAttempts = 8

// dropLegacyMasquerade takes the pre-E37 MASQUERADE rule (`! -o <iface>`, no
// source, which also caught loopback and broke the node's stub resolver) out of
// POSTROUTING. A node updated from before E37 keeps it from its last `awg-quick
// up`: the config on disk now carries the narrow rule in both PostUp and
// PostDown, so no bounce and no syncconf would ever take the wide one away.
// Deleted until iptables says there is none; that refusal is the normal end,
// not an error. Once per agent process: nothing adds the old rule any more.
// Caller holds restartMu.
func (a *Adapter) dropLegacyMasquerade(ctx context.Context, iface string) {
	a.mu.Lock()
	done := a.legacyDropped
	a.legacyDropped = true
	a.mu.Unlock()
	if done || a.cfg.AwgQuickBin == "" {
		return
	}
	removed := 0
	for i := 0; i < legacyDropAttempts; i++ {
		if _, err := a.cfg.command(ctx, "iptables", legacyMasqueradeDelete(iface)...); err != nil {
			break
		}
		removed++
	}
	// One line, the words the stand greps journalctl for: whether the update
	// took the pre-E37 rule away on this node.
	if removed > 0 {
		a.logger.Info("amneziawg: legacy MASQUERADE removed", "interface", iface, "copies", removed)
	}
}

// Tool output (even on failure) and wrapped launcher errors may include
// the complete configuration. Preserve only safe command and failure classes.
func awgCommandError(operation string, err error) error {
	var exit *exec.ExitError
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	case errors.As(err, &exit) && exit.ProcessState != nil:
		return fmt.Errorf("%s: exit status %d", operation, exit.ExitCode())
	default:
		return fmt.Errorf("%s failed", operation)
	}
}

func (a *Adapter) syncconf(parent context.Context, iface string, baseline ...[]Peer) error {
	if len(a.peerRetirements) != 0 {
		a.mu.Lock()
		in, desired := a.cfg.Inbound, a.sortedConfiguredPeersLocked()
		a.mu.Unlock()
		tables := append(a.retirementPeerTables(in), baseline...)
		if in.withDefaults().Interface != iface || !a.validPeerRetirements(in, desired) ||
			a.verifyPeerDeviceBound(in, desired, true, false, tables...) != nil {
			return errPeerRetirementUnconfirmed
		}
	}
	ctx, cancel := context.WithTimeout(parent, a.cfg.SyncTimeout)
	defer cancel()

	// The Linux CLI can read its config from an inherited pipe. Separate
	// diagnostics from the config and never create a second file of keys.
	if runtime.GOOS == "linux" && a.cfg.runCmd == nil {
		strip := exec.CommandContext(ctx, a.cfg.AwgQuickBin, "strip", a.cfg.ConfigPath)
		strip.Stderr = io.Discard
		strip.WaitDelay = time.Second
		stripped, err := strip.Output()
		defer clear(stripped)
		if err != nil {
			return awgCommandError("awg-quick strip", err)
		}
		if len(bytes.TrimSpace(stripped)) == 0 {
			return errors.New("awg-quick strip returned empty config")
		}
		sync := exec.CommandContext(ctx, a.cfg.AwgBin, "syncconf", iface, "/proc/self/fd/0")
		sync.Stdin = bytes.NewReader(stripped)
		sync.WaitDelay = time.Second
		if err := sync.Run(); err != nil {
			return awgCommandError("awg syncconf", err)
		}
		return nil
	}

	stripped, err := a.cfg.command(ctx, a.cfg.AwgQuickBin, "strip", a.cfg.ConfigPath)
	if err != nil {
		return awgCommandError("awg-quick strip", err)
	}

	tmp, err := os.CreateTemp("", "ice-awg-syncconf-*.conf")
	if err != nil {
		return fmt.Errorf("create temp: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(stripped); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp: %w", err)
	}

	_, err = a.cfg.command(ctx, a.cfg.AwgBin, "syncconf", iface, tmpPath)
	if err != nil {
		return awgCommandError("awg syncconf", err)
	}
	return nil
}

func (a *Adapter) restartViaSystemctl(parent context.Context, iface string) error {
	if a.cfg.SystemctlBin == "" {
		return errors.New("syncconf failed and no SystemctlBin configured for fallback")
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	if a.cfg.MultiDevice && !a.privateUnit(ctx, iface) {
		return errDeviceStartup
	}
	unit := "awg-quick@" + iface
	_, err := a.cfg.command(ctx, a.cfg.SystemctlBin, "restart", unit)
	if err != nil {
		return awgCommandError("systemctl restart", err)
	}
	return nil
}

func (a *Adapter) writeConfigSnapshot(inbound InboundConfig, peers []Peer) error {
	if err := a.writeConfigOnly(inbound, peers); err != nil {
		return err
	}
	return a.saveState()
}

func (a *Adapter) writeConfigOnly(inbound InboundConfig, peers []Peer) error {
	blob, err := a.renderConfig(inbound, peers)
	if err != nil {
		return fmt.Errorf("render amneziawg config: %w", err)
	}
	if err := writeConfig(a.cfg.ConfigPath, blob); err != nil {
		return err
	}
	return nil
}

// sortedPeers returns peers in deterministic AllowedIP order so successive
// renders produce byte-identical configs.
func sortedPeers(in map[string]Peer) []Peer {
	out := make([]Peer, 0, len(in))
	for _, p := range in {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AllowedIP < out[j].AllowedIP })
	return out
}

// ensureCIDR appends /32 to a bare IP. Pass-through if already in CIDR form.
func ensureCIDR(ip string) string {
	if strings.Contains(ip, "/") {
		return ip
	}
	return ip + "/32"
}

// Installed reports whether AmneziaWG is on this machine, and it takes BOTH
// halves: the userspace tools and the kernel module.
//
// Half of it is not an installation. `awg` present with no module answers every
// command with an error at the first interface it is asked to bring up, and the
// panel showing such a node as carrying AmneziaWG is exactly the lie this field
// exists to stop. So a disagreement reports false and says which half is
// missing, rather than true on the strength of the half that is there.
//
// Р Р†РЎв„ўР’В  The userspace amneziawg-go implementation needs no module and would be
// reported false here. Nothing refuses anything on this field, it is shown, and
// the log line says what was found; a node running amneziawg-go is a case to
// teach this function about when one actually exists, not one to guess at now.
func (a *Adapter) Installed() bool {
	present := core.BinaryPresent(a.cfg.AwgBin) && core.BinaryPresent(a.cfg.AwgQuickBin)
	// Present is not enough, and the stand proved it: ru-02 carries a binary
	// called `awg` that is ordinary wireguard-tools v1.0.20210914. It answers
	// every command and speaks none of the obfuscation, so a check that looked
	// only for the file would report this node as running AmneziaWG.
	genuine := present && a.toolsAreAmneziawg()
	module := kernelModuleLoaded()
	if genuine != module {
		a.logger.Warn("amneziawg is half installed, reporting it as not installed",
			"awgBinPresent", present,
			"toolsAreAmneziawg", genuine,
			"kernelModule", module,
			"awgBin", a.cfg.AwgBin)
	}
	return genuine && module
}

// toolsAreAmneziawg asks the binary who it is.
//
// amneziawg-tools and wireguard-tools both answer `--version` with
// "<name> vX - <url>", and the name is the only thing that tells them apart:
// the fork keeps every command, every flag and the file name. A node with the
// wrong one accepts the config, brings the interface up and carries traffic
// with NO obfuscation at all, which is the failure this whole product exists to
// avoid, and it looks healthy the entire time.
//
// Asked through core.VersionProbe, so the binary runs again only when the file
// changes. A failure to run it at all (missing, not executable, timeout) counts
// as "not amneziawg": an answer we could not get is not a yes.
func (a *Adapter) toolsAreAmneziawg() bool {
	out, verdict := a.toolsAnswer()
	if out != "" && !verdict {
		a.mu.Lock()
		fresh := a.toolsWarned != out
		a.toolsWarned = out
		a.mu.Unlock()
		if fresh {
			a.logger.Warn("the binary at AwgBin is not amneziawg-tools",
				"awgBin", a.cfg.AwgBin, "version", strings.TrimSpace(out))
		}
	}
	return verdict
}

// toolsAnswer is what `awg --version` printed and whether it names amneziawg.
func (a *Adapter) toolsAnswer() (string, bool) {
	out, ok := a.tools.Answer(a.cfg.AwgBin, []string{"--version"}, core.RunForOutput(a.cfg.command))
	return out, ok && strings.Contains(strings.ToLower(out), "amneziawg")
}

// ToolsVersion implements core.ToolsVersioner with `awg --version`
// ("amneziawg-tools v1.0.20260618-2 - ..." gives "1.0.20260618-2"), the
// component amneziawg-tools in the version manifest. Empty when the binary is
// not amneziawg-tools at all: wireguard-tools under the name `awg` has a version
// too, and reporting it here would put a number for the wrong program beside
// the AmneziaWG pin.
var _ core.ToolsVersioner = (*Adapter)(nil)

func (a *Adapter) ToolsVersion() string {
	out, genuine := a.toolsAnswer()
	if !genuine {
		return ""
	}
	return core.ParseVersion([]byte(out))
}

// CoreVersion implements core.Versioner with the KERNEL MODULE's version, read
// from /sys/module/amneziawg/version (the file `modinfo` reads, without an
// exec on every poll). The module is the core here: it speaks the protocol,
// and its tag carries the protocol generation (v1.x against v3.x), which is
// the one number an operator needs off this card. The tools version is not
// folded into this string; two numbers in one field are one the panel cannot
// compare. Empty when the module is not loaded.
//
// Р В Р’В¤7.1: every generation's module calls itself 1.0.0 there (Р В Р’В¤7.0 on se-02), so
// the version the bootstrap INSTALLED wins, from AMNEZIAWG_MODULE_VERSION, but
// only while the loaded module is that build: its srcversion has to match
// AMNEZIAWG_MODULE_SRCVERSION. A module swapped since (a reinstall by hand, a
// build that did not load) falls back to what /sys/module says, which is a
// number the panel will not mistake for the pin.
func (a *Adapter) CoreVersion() string {
	b, err := os.ReadFile(moduleVersionPath)
	if err != nil {
		return ""
	}
	if a.cfg.ModuleVersion != "" && a.cfg.ModuleSrcVersion != "" {
		if src, err := os.ReadFile(moduleSrcVersionPath); err == nil && strings.TrimSpace(string(src)) == a.cfg.ModuleSrcVersion {
			return a.cfg.ModuleVersion
		}
	}
	return strings.TrimSpace(string(b))
}

// AwgProtocol implements core.AwgProtocolReporter: the generation of the loaded
// module, read off the version CoreVersion reports. The major number is the
// generation (3.1.20260906 is 3, 1.0.20260611 is 1); a 3.1 module built by
// DKMS without the bootstrap's env says 3.1.20260812, still 3.
//
// 1.0.0 is not 1. It is what a raw build of EITHER generation writes to
// /sys/module (Р В Р’В¤7.0 on se-02), and ru-02 carried such a module; reading it as 1
// would refuse a 3.1 profile on a node that may well serve it. Unknown instead:
// the panel refuses on a fact only. So is 2.x, which nothing here measured.
var _ core.AwgProtocolReporter = (*Adapter)(nil)

func (a *Adapter) AwgProtocol() int {
	return awgProtocolOf(a.CoreVersion())
}

// AwgGenerations: what this agent can bring up, whatever the module is. The
// panel refuses a 3.1 profile onto a node that does not list 3 (t07-6).
func (a *Adapter) AwgGenerations() []int {
	if a.v3 == nil {
		return []int{1}
	}
	return []int{1, 3}
}

func awgProtocolOf(version string) int {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if v == "" || v == "1.0.0" {
		return 0
	}
	major, _, _ := strings.Cut(v, ".")
	switch major {
	case "1":
		return 1
	case "3":
		return 3
	}
	return 0
}

// moduleVersionPath and moduleSrcVersionPath are variables so the tests can
// point them at files.
var (
	moduleVersionPath    = "/sys/module/amneziawg/version"
	moduleSrcVersionPath = "/sys/module/amneziawg/srcversion"
)

// kernelModuleLoaded reports whether the amneziawg kernel module is loaded.
//
// /sys/module rather than shelling out to lsmod: this runs on every healthcheck
// poll, and the directory is the same thing lsmod reads. Absent on a kernel
// without the module, and on any non-Linux host, which is the right answer in
// both cases.
func kernelModuleLoaded() bool {
	info, err := os.Stat("/sys/module/amneziawg")
	return err == nil && info.IsDir()
}

// ReservedPorts: none. AmneziaWG is a kernel interface driven through the awg
// CLI, so there is no loopback API to hold a port, and the listen port itself
// is the inbound the panel already knows.
//
// Empty rather than absent, same rule as the other two: an answer, not a
// silence.
func (a *Adapter) ReservedPorts() []core.ReservedPort { return nil }
