package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const Name = "xray"

// apiCallTimeout caps the live HandlerService calls (`xray api adu`/`rmu`). The
// API is loopback IPC, so this is generous headroom, not a tight budget.
const apiCallTimeout = 5 * time.Second

// Config is the per-instance settings for an XrayAdapter.
type Config struct {
	// BinaryPath to the `xray` executable. If empty, the adapter runs in
	// "config-only" mode (writes config.json but doesn't spawn xray), useful
	// for tests and dev environments without xray installed.
	BinaryPath string

	// ConfigPath is where the generated config.json is written. The xray
	// subprocess is invoked with `xray run -c <ConfigPath>`.
	ConfigPath string

	// Inbound is the static REALITY+VLESS settings; slice 23 will move these
	// into the inbounds table per node.
	Inbound InboundConfig

	// RunCmd is the injectable command runner used by GetStats to invoke
	// `xray api statsquery -server 127.0.0.1:<ApiPort> -pattern user -reset`.
	// Defaults to os/exec; tests inject a fake to assert behaviour without
	// shelling out.
	RunCmd RunCmdFunc

	// MemoryLimitBytes arms the subprocess memory watchdog for xray when > 0
	// (0 = off, the pre-2026-08 behaviour). main.go derives it from a percent
	// of host RAM. See subprocess.Config.MemoryLimitBytes for the trade-off:
	// a restart drops live connections, so this ceiling is meant to sit high.
	//
	// xray specifically because that is where the memory problem showed up in
	// the field (XHTTP inbounds); the mechanism itself is protocol-agnostic
	// and can be armed for other cores by passing a limit the same way.
	MemoryLimitBytes uint64
}

// RunCmdFunc executes an external command synchronously and returns its
// combined output. Mirrors the type used by Hysteria/AmneziaWG/Naive
// adapters for consistency.
type RunCmdFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

type Adapter struct {
	cfg    Config
	logger *slog.Logger

	// mu protects in-memory state (users, cfg.Inbound, proc, started). Held
	// ONLY for fast ops. The slow config-render + subprocess Stop/Start runs
	// under restartMu, so Healthy()/GetStats (which take mu briefly) never
	// block behind a multi-second restart. Bug #1.
	mu                sync.Mutex
	users             map[string]xrayClient  // key: userId
	started           bool                   // set true after first successful regenerateAndRestart
	retirementPending bool                   // retry removing listeners after a failed render
	sourceOnly        map[string]bool        // withdrawn source users cannot reenter ordinary Direct
	sourceLeases      map[string]sourceLease // keyed by user ID, under mu and restartMu
	sourceRevoked     map[string]int64       // highest retired source revision, under mu
	sourceRetiredKeys map[string]string      // credential to owner, under mu
	procLifetime      context.Context        // shared by this drawing and its restarts
	sourceClock       *sourceProcessClock    // only mutated under restartMu and mu

	// versions remembers `xray version` until the binary on disk changes: the
	// installer replaces xray under a running agent, and a once-per-process
	// answer kept reporting the old version after exactly that.
	versions core.VersionProbe

	// cascade holds the optional C3 chaining fragments (link-in inbound,
	// link-out outbound, routing rules) for THIS node's hop, pushed by the
	// panel via ApplyInbound. nil = node is not part of any cascade, in which
	// case rendering is byte-identical to a plain node.
	cascade *CascadeFragments

	// cascadeFromNode says the cascade in THIS push came from the node-level
	// block, so the transitional copy still riding on the inbound is not ours to
	// read (see ApplyCascade).
	//
	// Per push, not latched once and for all. An agent that outlives a rollback
	// of the panel to a version that only sends the inbound copy would otherwise
	// go on ignoring it and sit without a cascade, silently and for good. It is
	// therefore written on EVERY ApplyCascade, including the one that carries
	// nothing, which is why the server calls it even when there is nothing to
	// deliver.
	cascadeFromNode bool

	// chainHolds: the chain process holds this node's cascade in this push
	// (core.ChainAware, E47). Then the legs are the chain's, a nil
	// ApplyCascade clears the cascade, and the copy on the inbound is not read.
	chainHolds bool

	// selfSteal is the K9-B local TLS fallback, running only while the inbound
	// is REALITY self-steal mode. nil otherwise. Lifecycle is managed in
	// regenerateAndRestart under restartMu; the field is read under a.mu.
	selfSteal *selfStealServer

	proc            *subprocess.Subprocess
	sessionTicket   sessionTicket
	torrentRecorder *torrentRecorder
	torrentProcess  *subprocess.Subprocess
	torrentInbounds map[string]InboundConfig

	// Restart tally (under mu). Lives on the ADAPTER, not on Subprocess, on
	// purpose: every config push builds a fresh Subprocess, so per-process
	// counters would reset to zero at the worst possible moment. Fed by
	// recordRestart via subprocess.Config.OnRestart, read by RestartStats.
	restartsCrash     int
	restartsMemory    int
	lastRestartAt     time.Time
	lastRestartReason string
	// countingSince: when this adapter started tallying (agent start). Sent
	// alongside the counters so a bare "3 restarts" has a time window.
	countingSince time.Time

	// inbounds holds every inbound the panel has pushed, keyed by its panel id.
	// cfg.Inbound remains the install-time/legacy single inbound and is used
	// when the panel is older and sends no id.
	//
	// A map rather than a slice: a push REPLACES one inbound by identity, and
	// the panel sends them one call at a time. Order is restored on render by
	// sorting on the key, so a config regenerated from the same state is
	// byte-identical - otherwise every push would look like a change and
	// restart the core for nothing.
	inbounds map[string]InboundConfig

	// policy is the node-level routing policy (dto.NodePolicy.Rules), which
	// belongs to the NODE and not to any one inbound: it is pushed once per
	// applyInbounds and rendered into the single routing block every inbound
	// shares. nil = no policy, which renders exactly as before it existed.
	policy []dto.NodePolicyRule

	// dns is the resolver the node's users get (dto.DnsCfg), pushed once per
	// applyInbounds alongside the policy. It belongs to the NODE for a hard
	// reason: the core keeps ONE dns section per process, and this process is
	// the node's. nil = no section at all, the state every node is in today.
	dns *dto.DnsCfg

	// geo is the fingerprint of the geo files xray reads, as the last push
	// named them; geoRunning is the one the running process started with.
	// They differ when a push replaced a `.dat` under an unchanged config,
	// and FlushGeo is what closes the gap (core.GeoReceiver).
	geo        string
	geoRunning string

	// policyDrawn (A-232): the policy report of the last render in force.
	policyDrawn *dto.PolicyDrawn
	// The inputs and router of the last successful application to this process.
	appliedEntry       *CascadeFragments
	appliedEntryPolicy []dto.NodePolicyRule
	appliedRouter      [32]byte

	// restartMu serializes regenerateAndRestart so concurrent config changes
	// can't race the subprocess swap. Never held together with mu across IO.
	restartMu        sync.Mutex
	configPublished  bool // restartMu: the last full drawing completed without a publication error
	publishedTCP     *xrayTCPCheck
	tcpBatchKeep     map[string]struct{}
	tcpBatchWitness  *xrayTCPWitness
	tcpBatchRetiring bool
	tcpBatchDeferred bool

	// An interrupted entry can stop without restartMu. Serialize every child
	// stop through Wait and every launch through publication under entryLaunchMu
	// so a concurrent stop cannot free relay ports while the old child can dial.
	entryLaunchMu         sync.Mutex
	entryHalted           bool
	profilePaths          profilePaths
	sourceGates           *sourceGateDrawing    // entryLaunchMu; reserve closed ports until the process stops
	sourceRemovalPending  map[string]bool       // restartMu; an uncertain withdrawal still needs publication
	profileHops           map[string]profileHop // restartMu
	profileEpoch          uint64
	profileRemovalPending map[string]bool // restartMu, until successful retry
}

// PolicyDrawn implements core.PolicyDrawnReporter (A-232): what the last render
// in force did with the node policy; nil until one is.
func (a *Adapter) PolicyDrawn() *dto.PolicyDrawn {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.policyDrawn
}

// RendersSockopt implements core.SockoptRenderer.
func (a *Adapter) RendersSockopt() bool { return true }

// ApplyPolicy implements core.PolicyReceiver: store the node-level policy and
// re-render if it actually changed.
//
// Compared by its rendered form rather than by struct equality: the rules carry
// slices, and a push that repeats the same policy has to be a no-op. Without
// that, every applyInbounds would look like a change and restart the core,
// dropping every live connection on the node for nothing.
//
// An empty or absent policy is a legitimate state and not "leave what you had":
// it is how a policy gets REMOVED, and treating it as no news would leave the
// last one running forever.
func (a *Adapter) ApplyPolicy(raw json.RawMessage) error {
	var parsed dto.NodePolicy
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return fmt.Errorf("xray ApplyPolicy: %w", err)
		}
	}

	// Reject an action this core cannot render BEFORE storing it, so a bad
	// policy cannot wedge every later render.
	if _, err := buildPolicyRules(parsed.Rules); err != nil {
		return fmt.Errorf("xray ApplyPolicy: %w", err)
	}

	a.mu.Lock()
	if len(a.sourceLeases) != 0 && !supportsSourceTopology(a.cascade, parsed.Rules) {
		a.mu.Unlock()
		return errSourceTopology
	}
	unchanged := policyEqual(a.policy, parsed.Rules)
	if unchanged {
		a.mu.Unlock()
		return nil
	}
	prev := a.policy
	a.policy = parsed.Rules
	count := len(parsed.Rules)
	a.mu.Unlock()

	a.logger.Info("xray ApplyPolicy: policy changed, regenerating", "rules", count)
	err := a.regenerateAndRestart(context.Background())
	if isRefused(err) {
		// Same rule as ApplyInbound (A-130): what the core refused is not kept.
		a.mu.Lock()
		if policyEqual(a.policy, parsed.Rules) {
			a.policy = prev
		}
		a.mu.Unlock()
	}
	return err
}

// ApplyDns implements core.DnsReceiver: store the node's resolver and re-render
// if it actually changed.
//
// Separate from ApplyPolicy rather than bundled with it, although both arrive in
// the same request: they are independent settings, and a policy this core cannot
// render must not also cost the operator the resolver change they made in the
// same save. The price is that changing BOTH in one push restarts the core
// twice, which is the shape applyInbounds already has for policy and inbounds.
//
// Compared by its rendered form, like the policy: the struct carries slices, and
// a push repeating the same resolver has to be a no-op or every applyInbounds
// would restart the core and drop every live connection on the node.
//
// An absent resolver is a legitimate state and not "leave what you had": it is
// how one gets REMOVED, and reading it as no news would leave the node
// answering through a resolver the operator has taken off it.
func (a *Adapter) ApplyDns(raw json.RawMessage) error {
	var parsed *dto.DnsCfg
	if len(raw) > 0 && string(raw) != "null" {
		var decoded dto.DnsCfg
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return fmt.Errorf("xray ApplyDns: %w", err)
		}
		// A section with no servers is not a resolver, and rendering it would
		// hand xray an empty `servers` array, which it refuses - taking the
		// node's inbounds down with it.
		if len(decoded.Servers) == 0 {
			return errors.New("xray ApplyDns: a dns section with no servers")
		}
		parsed = &decoded
	}

	a.mu.Lock()
	if dnsEqual(a.dns, parsed) {
		a.mu.Unlock()
		return nil
	}
	prev := a.dns
	a.dns = parsed
	a.mu.Unlock()

	a.logger.Info("xray ApplyDns: resolver changed, regenerating", "named", parsed != nil)
	err := a.regenerateAndRestart(context.Background())
	if isRefused(err) {
		// Same rule as ApplyInbound (A-130): what the core refused is not kept.
		a.mu.Lock()
		if a.dns == parsed {
			a.dns = prev
		}
		a.mu.Unlock()
	}
	return err
}

// ApplyCascade implements core.CascadeReceiver: take this node's hop in a
// cascade from the node-level block and re-render if it changed.
//
// nil means the push carried no node-level cascade. That is a legitimate and,
// for one release, the NORMAL state: the panel sends the block and the old
// inbound copy from the same object, and an agent that understands both prefers
// the block. So nil here does not clear anything, it hands the decision back to
// ApplyInbound, which is where the transitional copy is read.
//
// Compared by its rendered form, like the policy and the resolver: a push that
// repeats the same chain has to be a no-op, or every applyInbounds would restart
// the core and drop every live connection on the node.
func (a *Adapter) ApplyCascade(fragments json.RawMessage) error {
	var parsed *CascadeFragments
	if len(fragments) > 0 && string(fragments) != "null" {
		var decoded CascadeFragments
		if err := json.Unmarshal(fragments, &decoded); err != nil {
			return fmt.Errorf("xray ApplyCascade: %w", err)
		}
		parsed = &decoded
	}

	a.mu.Lock()
	if len(a.sourceLeases) != 0 && (parsed != nil || a.chainHolds) {
		a.mu.Unlock()
		return errSourceTopology
	}
	// Written on every call: the flag means "in this push", see its declaration.
	// While the chain holds the cascade, nothing on the inbound is ours to read
	// either (E47).
	a.cascadeFromNode = parsed != nil || a.chainHolds
	if parsed == nil && a.chainHolds {
		// The legs are the chain's: whatever this core drew of the cascade before
		// (a transit's link-in from the inbound copy, bound to the port the chain
		// now needs) goes, in one restart, and only if there was something.
		if a.cascade == nil {
			a.mu.Unlock()
			return nil
		}
		prev := a.cascade
		a.cascade = nil
		a.mu.Unlock()
		a.logger.Info("xray ApplyCascade: the chain process holds the cascade, dropping the legs from xray")
		return a.revertRefusedCascade(a.regenerateAndRestart(context.Background()), nil, prev)
	}
	if parsed == nil || cascadeEqual(a.cascade, parsed) {
		a.mu.Unlock()
		return nil
	}
	prev := a.cascade
	a.cascade = parsed
	a.mu.Unlock()

	a.logger.Info("xray ApplyCascade: cascade changed, regenerating")
	return a.revertRefusedCascade(a.regenerateAndRestart(context.Background()), parsed, prev)
}

// revertRefusedCascade: same rule as ApplyInbound (A-130), what the core
// refused is not kept. `stored` is what the call put in a.cascade; a newer
// value there is not ours to undo.
func (a *Adapter) revertRefusedCascade(err error, stored, prev *CascadeFragments) error {
	if !isRefused(err) {
		return err
	}
	a.mu.Lock()
	if a.cascade == stored {
		a.cascade = prev
	}
	a.mu.Unlock()
	return err
}

// SetChainHolds implements core.ChainAware; the server calls it before
// ApplyCascade on every push.
func (a *Adapter) SetChainHolds(held bool) {
	a.mu.Lock()
	a.chainHolds = held
	a.mu.Unlock()
}

// NoteGeo implements core.GeoReceiver: remember what the files are now. No
// restart here; see FlushGeo.
func (a *Adapter) NoteGeo(fingerprint string) {
	a.mu.Lock()
	a.geo = fingerprint
	a.mu.Unlock()
}

// FlushGeo implements core.GeoReceiver: restart a running xray whose process
// started before the files it reads were replaced. A push that restarted it
// anyway already closed the gap, and an xray that runs nothing has nothing to
// reload; its next start reads what is there.
func (a *Adapter) FlushGeo(ctx context.Context) error {
	a.mu.Lock()
	stale := a.proc != nil && a.geo != a.geoRunning
	a.mu.Unlock()
	if !stale {
		return nil
	}
	a.logger.Info("xray: geo files changed under a running config, restarting")
	return a.regenerateAndRestart(ctx)
}

func policyEqual(a, b []dto.NodePolicyRule) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ja) == string(jb)
}

// ScopePush lets the inbounds in this push share a single socket-table scan.
// Each unchanged binding rechecks its descriptor and Retain confirms all of
// the listeners again before the server can acknowledge the push.
func (a *Adapter) ScopePush(keep []string) {
	keepSet := make(map[string]struct{}, len(keep))
	for _, id := range keep {
		keepSet[id] = struct{}{}
	}
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.tcpBatchKeep = keepSet
	a.tcpBatchWitness = nil
	a.tcpBatchRetiring = false
	a.tcpBatchDeferred = false
	// Provisional success is only safe for an already confirmed drawing.
	if len(keepSet) == 0 || !a.configPublished || a.publishedTCP == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	retiring := a.retirementPending
	keepsTCP := false
	for id, in := range a.inbounds {
		if _, kept := keepSet[id]; !kept {
			retiring = true
		} else if a.publishedTCP.requires(in.withDefaults().Tag) {
			keepsTCP = true
		}
	}
	a.tcpBatchRetiring = retiring && keepsTCP
}

// RetainInbounds implements core.InboundReconciler: forget every inbound the
// panel no longer sends, then re-render if anything was dropped.
//
// This is what makes deletion work at all. The push arrives inbound by inbound,
// so an adapter that only ever adds keeps serving a deleted one indefinitely -
// a listener the operator believes is gone, still accepting its old users.
//
// A push carrying NO xray inbounds is meaningful, not a no-op to ignore: it
// means the last one was removed. Note the deliberate exception below for the
// legacy single inbound.
func (a *Adapter) RetainInbounds(keep []string) error {
	keepSet := make(map[string]struct{}, len(keep))
	for _, id := range keep {
		keepSet[id] = struct{}{}
	}

	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	defer func() {
		a.tcpBatchKeep = nil
		a.tcpBatchWitness = nil
		a.tcpBatchRetiring = false
		a.tcpBatchDeferred = false
	}()
	if a.tcpBatchDeferred && !maps.Equal(a.tcpBatchKeep, keepSet) {
		return errors.New("Xray inbound retention scope changed during deferred recovery")
	}
	a.mu.Lock()
	dropped := make(map[string]struct{})
	for id := range a.inbounds {
		if _, ok := keepSet[id]; !ok {
			delete(a.inbounds, id)
			dropped[id] = struct{}{}
		}
	}
	if len(dropped) > 0 {
		// A future listener with the same ID must start without credentials
		// granted to the retired listener. An exhausted scope means remove.
		for id, user := range a.users {
			if user.Inbounds == "" {
				continue // the legacy unrestricted roster has no binding to retire
			}
			scoped := strings.Split(user.Inbounds, ",")
			kept := scoped[:0]
			for _, binding := range scoped {
				if _, retired := dropped[binding]; !retired {
					kept = append(kept, binding)
				}
			}
			if len(kept) == 0 {
				if user.SourceIPv4 != "" {
					a.dropSourceGrantLocked(id)
				} else {
					delete(a.users, id)
				}
			} else {
				user.Inbounds = strings.Join(kept, ",")
				a.users[id] = user
			}
		}
		a.retirementPending = true
	}
	retiring := a.retirementPending
	remaining := len(a.inbounds)
	// ApplyCascade(nil) deliberately defers clearing the node-level drawing so
	// an inbound copy arriving later in the same transitional push can win.
	// When this push carries no inbounds at all, there is no later copy: retain
	// must remove the last cascade rather than render it forever by itself.
	previousCascade := a.cascade
	clearCascade := remaining == 0 && !a.cascadeFromNode && previousCascade != nil
	if clearCascade {
		a.cascade = nil
	}
	// The install-time inbound has no panel id and is not managed here; it only
	// applies while the panel has pushed nothing identified, and only when it is
	// usable at all. On a node installed empty it carries no REALITY key, so
	// with the last inbound gone there is nothing to fall back TO - the node
	// then serves nobody, which is a legitimate state and not an error.
	legacyOnly := remaining == 0 && a.cfg.Inbound.RealityPrivateKey != ""
	servesNobody := remaining == 0 && !legacyOnly
	a.mu.Unlock()

	if !retiring && !clearCascade {
		if len(a.tcpBatchKeep) > 0 && a.publishedTCP != nil &&
			(!a.configPublished || !a.publishedTCPReady(context.Background(), "", false)) {
			a.configPublished = false
			return errXrayTCPReady
		}
		return nil
	}
	a.logger.Info("xray: inbounds removed by the panel, regenerating",
		"dropped", len(dropped), "remaining", remaining, "cascadeRemoved", clearCascade,
		"fallingBackToInstallTime", legacyOnly, "servesNobody", servesNobody)
	ctx := context.Background()
	a.tcpBatchDeferred = false // Only the retained inbounds and credentials are left now.
	err := a.regenerateLocked(ctx)
	if err == nil && retiring {
		a.mu.Lock()
		a.retirementPending = false
		a.mu.Unlock()
	}
	if err != nil && clearCascade {
		a.mu.Lock()
		if a.cascade == nil {
			a.cascade = previousCascade
		}
		a.mu.Unlock()
	}
	if err != nil && retiring {
		// A refused render can leave the old listener serving revoked users.
		// Stop the old process and keep the deletion pending for the next push.
		return errors.Join(err, a.Stop(ctx))
	}
	return err
}

// inboundTagFor derives a per-inbound xray tag from the panel's inbound id.
//
// Unique because xray refuses a config with two identically tagged inbounds -
// and refuses the WHOLE config, so a clash would take every inbound down, not
// just the offender. Stable because traffic counters are tagged with it: a tag
// that changed between pushes would read as a new inbound and zero the
// accounting on this node.
//
// Derived from the id rather than random for that same reason, and prefixed
// with the base tag so a human reading the config still sees what it is.
//
// The WHOLE id (A-131, 22.10): the first 8 characters were taken, and two
// bindings whose ids share them (1 in about 4 billion per pair with random
// uuids, every pair of fixtures like ...0001 and ...0002 that differ at the
// end) got one tag, and xray refused the node's whole config. The tags of a
// running core change once with this, which costs nothing extra: the agent's
// update restarts xray, and its counters start over then anyway.
func inboundTagFor(inboundID, baseTag string) string {
	if baseTag == "" {
		baseTag = "vless-in"
	}
	return baseTag + "-" + inboundID
}

// recordRestart accumulates what the supervisor did. Called from the
// subprocess watcher goroutine with no subprocess lock held, so taking a.mu
// here keeps the existing a.mu -> subprocess.mu ordering intact.
func (a *Adapter) recordRestart(ev subprocess.RestartEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ev.Reason == subprocess.RestartReasonMemory {
		a.restartsMemory++
	} else {
		a.restartsCrash++
	}
	a.lastRestartAt = ev.At
	a.lastRestartReason = string(ev.Reason)
}

// RestartStats implements the optional core.RestartReporter interface so
// /healthz can surface the tally (and the panel can put it on the node card).
func (a *Adapter) RestartStats() core.RestartStats {
	a.mu.Lock()
	st := core.RestartStats{
		Crash:            a.restartsCrash,
		Memory:           a.restartsMemory,
		LastAt:           a.lastRestartAt,
		LastReason:       a.lastRestartReason,
		SinceAt:          a.countingSince,
		MemoryLimitBytes: a.cfg.MemoryLimitBytes,
	}
	proc := a.proc
	a.mu.Unlock()
	// Sampled outside a.mu: RSSBytes takes the subprocess lock, and there is no
	// reason to hold both.
	if proc != nil {
		st.RSSBytes = proc.RSSBytes()
	}
	return st
}

// New builds an adapter; nothing is spawned until Start is called.
func New(cfg Config, logger *slog.Logger) *Adapter {
	if cfg.RunCmd == nil {
		cfg.RunCmd = defaultRunCmd
	}
	return &Adapter{
		cfg:           cfg,
		logger:        logger,
		users:         make(map[string]xrayClient),
		inbounds:      make(map[string]InboundConfig),
		countingSince: time.Now(),
	}
}

func defaultRunCmd(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (a *Adapter) Name() string { return Name }

// Engine reports the native proxy core (xray-core).
func (a *Adapter) Engine() string { return "xray" }

// CoreVersion returns the xray-core version (e.g. "26.3.27") from `xray version`,
// asked again only when the binary changes, the same rule as every other core.
// Returns "" in config-only mode (no binary) or if the query fails. The panel
// gates cascade exit selection (vlessRoute) on >= 25.9.5.
func (a *Adapter) CoreVersion() string {
	a.mu.Lock()
	bin := a.cfg.BinaryPath
	run := a.cfg.RunCmd
	a.mu.Unlock()
	return a.versions.Version(bin, []string{"version"}, core.RunForOutput(run))
}

// Provisioned implements core.Provisionable: xray can run once it has either a
// pushed inbound or install-time REALITY keys. Shares the condition with Start
// so "deferred" and "not provisioned" cannot drift apart.
func (a *Adapter) Provisioned() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.inbounds) > 0 || a.cfg.Inbound.RealityPrivateKey != ""
}

// Start writes the initial config to disk and spawns xray.
// If REALITY keys are not yet configured (deferred via ApplyInbound), Start
// is a no-op, the adapter will activate on the first ApplyInbound call.
func (a *Adapter) Start(ctx context.Context) error {
	if !a.Provisioned() {
		a.logger.Info("xray adapter: no REALITY key yet, waiting for ApplyInbound from panel")
		return nil
	}
	return a.regenerateAndRestart(ctx)
}

// Idle implements core.Idler. By the time the server calls it, RetainInbounds
// of the same push has already dropped every inbound this core held, so the
// render finds nothing to serve and stops the process (regenerateAndRestart).
// A no-op when nothing runs.
func (a *Adapter) Idle(ctx context.Context) error {
	a.mu.Lock()
	running := a.proc != nil
	a.mu.Unlock()
	if !running {
		return nil
	}
	return a.regenerateAndRestart(ctx)
}

// Stop terminates the subprocess and the K9-B self-steal fallback. The on-disk
// config is left in place. Reads+clears the shared fields under a.mu, then does
// the slow Shutdown/Stop with the lock released (a.mu is never held across IO).
func (a *Adapter) Stop(ctx context.Context) error {
	a.entryLaunchMu.Lock()
	defer a.entryLaunchMu.Unlock()
	return a.stopLocked(ctx)
}
func (a *Adapter) stopLocked(ctx context.Context) error {
	a.profileEpoch++
	defer a.profilePaths.retireExcept(nil)
	a.profilePaths = nil
	defer a.sourceGates.close()
	a.sourceGates = nil
	a.mu.Lock()
	a.started = false
	proc := a.proc
	a.proc = nil
	a.procLifetime = nil
	clock := a.sourceClock
	a.sourceClock = nil
	ss := a.selfSteal
	recorder := a.torrentRecorder
	a.torrentRecorder = nil
	a.selfSteal = nil
	a.mu.Unlock()
	clock.stop()

	if recorder != nil {
		recorder.close()
	}
	if ss != nil {
		if err := ss.stop(ctx); err != nil {
			a.logger.Warn("xray self-steal stop failed", "err", err)
		}
	}
	if proc == nil {
		return nil
	}
	return proc.Stop(ctx)
}

// AddUser registers the user with the adapter. N1: it first tries a LIVE add
// via xray's HandlerService (`xray api adu`) so existing connections aren't
// dropped; only if that isn't possible (xray not up yet, config-only mode, or
// the API call fails) does it fall back to a full config-regen + restart.
//
// Idempotent: re-adding the same user with the same UUID is a no-op.
func (a *Adapter) AddUser(user core.User) error {
	return a.addUser(user, "")
}

// AddUserOn implements core.ScopedUserAdder (A-022): the user goes onto these
// inbounds of the node only, and off the others. The panel's squad decides
// which; before this every user was on every inbound of every node, so a
// squad limited what the subscription showed, not what a client could use.
func (a *Adapter) AddUserOn(user core.User, inboundIDs []string) error {
	ids := append([]string(nil), inboundIDs...)
	sort.Strings(ids)
	scope := strings.Join(ids, ",")
	if scope == "" {
		// Named on none of this core's inbounds: the server says so with
		// RemoveUser, and an empty scope here would read as "every inbound".
		return a.RemoveUser(user.UserID)
	}
	return a.addUser(user, scope)
}

func (a *Adapter) addUser(user core.User, scope string) error {
	return a.addUserWithSourceRelease(user, scope, false)
}

func (a *Adapter) addUserWithSourceRelease(user core.User, scope string, released bool) error {
	if user.XrayUUID == "" {
		// User has no Xray credentials, nothing to do.
		return nil
	}
	a.mu.Lock()
	existing, exists := a.users[user.UserID]
	if released {
		for id := range strings.SplitSeq(scope, ",") {
			if _, ok := a.inbounds[id]; !ok {
				a.mu.Unlock()
				return errSourceScope
			}
		}
	}
	// Identity only. `flow` used to be stamped here from a.cfg.Inbound, the
	// inbound this agent BOOTED with, which on a panel-provisioned node is
	// empty - so an operator could turn Vision on, watch the inbound apply, and
	// still serve every user without it, with no error anywhere. It also cannot
	// be one value per user: the same user is added to every inbound the node
	// serves, and Vision is only legal on raw. The inbound owns it now, see
	// buildUserInboundSettings.
	desired := xrayClient{
		ID:       user.XrayUUID,
		Email:    user.UserID,
		Login:    user.Username,
		Inbounds: scope,
	}
	if existing.SourceIPv4 != "" {
		if released || scope != existing.Inbounds || desired.ID != existing.ID {
			a.mu.Unlock()
			return errSourceScope
		}
		// A retry through the ordinary roster cannot erase a personal route.
		desired.SourceIPv4 = existing.SourceIPv4
	} else if a.sourceOnly[desired.Email] && !released {
		a.mu.Unlock()
		return errSourceScope
	}
	if a.sourceCredentialConflictLocked(desired) {
		a.mu.Unlock()
		return errSourceIdentity
	}
	if released {
		a.fenceSourceReplayLocked(desired.Email)
	}
	if exists && existing == desired {
		a.mu.Unlock()
		return nil
	}
	a.users[user.UserID] = desired
	dormant := a.dormantLocked()
	a.mu.Unlock()
	// Nothing to render onto yet: the user is cached and the first ApplyInbound
	// flushes them. See dormantLocked.
	if dormant {
		return nil
	}
	change := userChange{next: &desired}
	if exists {
		// A rename changes only the socks/http login: the user stays on the
		// vless/trojan/vmess inbounds they are on with the same id, and
		// re-adding them there would fail as a duplicate and fall back to a
		// restart. liveUpdateUser works that out from the pair.
		change.prev = &existing
	}
	if a.liveUpdateUser(context.Background(), change) {
		return nil
	}
	return a.regenerateAndRestart(context.Background())
}

/*
Is there anything for a user to be added TO?

A node that the panel has pushed no inbound to, and that was installed without
a REALITY key of its own, has no door for anyone to come through. Rendering for
it produces the management inbound and nothing else, so every AddUser spent a
config render, a `xray -test` and a restart to arrive at a config serving
nobody, and printed a warning doing it. On a node between install and first push
the panel re-sends its whole roster on every poll, so that is a warning per user
per poll, forever, about a state that is not an error.

⚠ THE CONDITION IS NOT "the install-time key is empty". That is the NORMAL
state of every panel-provisioned node: it is installed bare and gets its
inbounds pushed, and skipping the render there would mean users never reach the
config at all. What makes a node dormant is having neither source: no pushed
inbound AND no usable install-time one.

Caller must hold a.mu.
*/
func (a *Adapter) dormantLocked() bool {
	return len(a.inbounds) == 0 && a.cfg.Inbound.RealityPrivateKey == ""
}

// RemoveUser drops the user. N1: tries a live remove (`xray api rmu`) first,
// falling back to a restart. Idempotent: removing an unknown user is a no-op.
func (a *Adapter) RemoveUser(userID string) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	ctx := context.Background()
	a.mu.Lock()
	removed, ok := a.users[userID]
	if !ok {
		a.mu.Unlock()
		if !a.profileRemovalPending[userID] && !a.sourceRemovalPending[userID] {
			return nil
		}
		// The old process was stopped, but the replacement config still
		// needs to be validated and published before acknowledging retry.
		if err := a.regenerateLocked(ctx); err != nil {
			return err
		}
		delete(a.profileRemovalPending, userID)
		delete(a.sourceRemovalPending, userID)
		return nil
	}
	if removed.SourceIPv4 != "" {
		a.mu.Unlock()
		return a.withdrawSourceUserLocked(ctx, userID)
	}
	delete(a.users, userID)
	dormant := a.dormantLocked()
	a.mu.Unlock()

	// A failed render must not leave a previously accepted connection
	// usable. Retire the credential before any preparation or API call.
	a.entryLaunchMu.Lock()
	protected := a.profileRemovalPending[userID]
	for _, p := range a.profilePaths {
		if p.owner == removed.Email {
			protected = true
			p.bind(xrayClient{})
		}
	}
	a.entryLaunchMu.Unlock()
	if !protected && dormant {
		return nil
	}
	if !a.liveUpdateUserLocked(ctx, userChange{prev: &removed}) {
		if err := a.regenerateLocked(ctx); err != nil {
			if !protected {
				return err
			}
			if a.profileRemovalPending == nil {
				a.profileRemovalPending = make(map[string]bool)
			}
			a.profileRemovalPending[userID] = true
			return errors.Join(err, a.Stop(ctx))
		}
	}
	delete(a.profileRemovalPending, userID)
	return nil
}

type liveOp int

const (
	liveAdd liveOp = iota
	liveRemove
)

// userChange is one AddUser/RemoveUser as the live path needs to see it: the
// user as the running core carries them (prev, nil when new) and as they are
// to be (next, nil when removed). Membership per inbound, identity and the
// socks/http login all follow from the two.
type userChange struct {
	prev, next *xrayClient
}

// clientsBefore is the user list as the running core carries it, from the
// list after the change: next taken out, prev put back.
func clientsBefore(after []xrayClient, prev, next *xrayClient) []xrayClient {
	out := make([]xrayClient, 0, len(after)+1)
	for _, c := range after {
		if next != nil && c.Email == next.Email {
			continue
		}
		out = append(out, c)
	}
	if prev != nil {
		out = append(out, *prev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Email < out[j].Email })
	return out
}

// sameAccounts: two socks/http account lists that render the same.
func sameAccounts(a, b []xrayClient) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Login != b[i].Login || a[i].ID != b[i].ID {
			return false
		}
	}
	return true
}

// buildAduInbound renders the JSON that `xray api adu` consumes. It MUST be a
// full config with a top-level "inbounds" array: adu parses the file via
// serial.DecodeJSONConfig and reads conf.InboundConfigs (the "inbounds" key). A
// bare {tag,protocol,settings} object decodes to ZERO inbounds, so xray adds
// nobody yet exits 0 (prints "Added 0 user(s)"), which silently no-ops the live
// add. The single inbound carries the tag + protocol + a settings block with
// just the one user; buildUserInboundSettings keeps the client shape identical
// to the full config (vless -> clients[{id,email,flow}], trojan -> clients[
// {password,email}], etc).
// servedInboundsLocked returns the inbounds this adapter currently serves, in a
// deterministic order. a.mu MUST be held.
//
// The map is keyed by id, so the keys are sorted: without that the rendered
// config would differ between identical states and every push would look like a
// change. The install-time inbound is the answer only while the panel has pushed
// nothing identified - once it has, those are the truth.
func (a *Adapter) servedInboundsLocked() []InboundConfig {
	ids := make([]string, 0, len(a.inbounds))
	for id := range a.inbounds {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]InboundConfig, 0, len(ids))
	for _, id := range ids {
		out = append(out, a.inbounds[id])
	}
	if len(out) == 0 {
		return []InboundConfig{a.cfg.Inbound}
	}
	return out
}

// buildAduPayload builds the `xray api adu` document that adds one user to EVERY
// inbound the adapter serves.
//
// One entry per inbound, not one for the install-time inbound: a user has to
// exist on all of them, and the tags of the running config come from the pushed
// inbound ids (see inboundTagFor). Naming a tag that isn't in the running config
// makes adu add nobody, which sends AddUser down the restart path - and a restart
// drops every live connection on the node. That is exactly what happened on the
// field fleet the day multi-inbound landed: every single user added restarted the
// core, and long-lived sessions (a cascade, an SSH session through it) died with
// it.
func buildAduPayload(inbounds []InboundConfig, target xrayClient) ([]byte, error) {
	entries := make([]any, 0, len(inbounds))
	for _, in := range inbounds {
		entries = append(entries, buildAduInboundEntry(in, target))
	}
	return json.Marshal(map[string]any{"inbounds": entries})
}

func buildAduInboundEntry(inbound InboundConfig, target xrayClient) map[string]any {
	c := inbound.withDefaults()
	// listen+port must be present. adu re-validates this inbound through the
	// same conf.InboundDetour path as a full config, which rejects an AnyIP
	// listener with no port ("Listen on AnyIP but no Port(s) set in
	// InboundDetour"). Without them adu exits 0 having added 0 users, so every
	// live add silently no-ops into a full xray restart (dropping all live
	// connections; on a cascade entry that tears down the whole chain).
	// withDefaults() guarantees both (the real pushed port, else 443); adu never
	// binds the socket, the port only has to satisfy config validation. Mirrors
	// the full render in config.go.
	return map[string]any{
		// Whatever tag the renderer used for this inbound - ApplyInbound already
		// derived it from the panel's inbound id, so this is the tag the running
		// config actually carries.
		"tag":      c.Tag,
		"listen":   c.ListenHost,
		"port":     c.ListenPort,
		"protocol": userInboundProtocol(c),
		"settings": buildUserInboundSettings(c, []xrayClient{target}),
	}
}

// liveUpdateUser performs a single add/remove against the RUNNING xray via the
// HandlerService and keeps the on-disk config in sync. Returns true on success;
// false tells the caller to fall back to a full restart. restartMu-guarded so
// it can't race a regenerateAndRestart; a.mu only for the fast snapshot.
func (a *Adapter) liveUpdateUser(ctx context.Context, change userChange) bool {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	return a.liveUpdateUserLocked(ctx, change)
}

func (a *Adapter) liveUpdateUserLocked(ctx context.Context, change userChange) bool {

	a.mu.Lock()
	if !a.sourceAllowsLiveUserChangeLocked(change) {
		a.mu.Unlock()
		return false
	}
	clients := sortedClients(a.users)
	// EVERY inbound this node serves, not just the install-time one. A user
	// belongs on all of them, and the tags of the running config come from the
	// pushed inbound ids - so a live op aimed at the install-time inbound names
	// a tag that is not there, adds nobody, and sends the caller into a restart.
	inbounds := a.servedInboundsLocked()
	cascade := a.cascade
	policy := a.policy
	dns := a.dns
	config := a.cfg
	cfgPath, binPath, run := config.ConfigPath, config.BinaryPath, config.RunCmd
	proc, lifetime := a.proc, a.procLifetime
	var sourceDeadline time.Time
	if a.sourceClock != nil {
		sourceDeadline = a.sourceClock.deadline
	}
	var torrentWebhook string
	if a.torrentRecorder != nil && a.torrentProcess == proc && proc != nil {
		torrentWebhook = a.torrentRecorder.url
	}
	a.mu.Unlock()

	// Live mgmt only works against a running xray (HandlerService up). In
	// config-only mode, before the first start, or mid-restart, bail to the
	// restart path.
	if binPath == "" || run == nil || proc == nil || !proc.Running() {
		return false
	}

	// The on-disk config follows the change so a later restart has the same user
	// set (and the same cascade fragments). Rendered from the full inbound set,
	// the same way regenerateAndRestart does it: rendering the single
	// install-time inbound here would overwrite a multi-inbound config on disk
	// with one that serves a fraction of it. Written at the end, see there.
	blob, err := renderMultiConfigInto(inbounds, clients, cascade, inbounds[0].withDefaults().ApiPort, policy, dns, torrentWebhook, nil)
	if err != nil {
		return false
	}

	a.entryLaunchMu.Lock()
	paths, sourceGates := a.profilePaths, a.sourceGates
	var proof sourceGeneration
	if sourceGates != nil {
		defer a.entryLaunchMu.Unlock()
		if a.entryHalted || !a.configPublished {
			return false
		}
		proof, err = sourceGates.confirmSourceGeneration(ctx, proc, lifetime, sourceDeadline, config)
		if err != nil {
			return false
		}
		blob, err = sourceGates.withPublicRoster(blob, change)
		if err != nil {
			return false
		}
	} else {
		a.entryLaunchMu.Unlock()
	}
	if len(paths) > 0 || cascadeDrawingOf(cascade) == dto.PolicyDrawingHandover {
		candidate, next, e := a.profileTCPConfig(blob, paths)
		if e != nil {
			return false
		}
		defer next.retireExcept(paths)
		if len(next) != len(paths) {
			return false
		}
		for k, p := range next {
			if paths[k] == nil || paths[k].profileTCP != p.profileTCP {
				return false
			}
		}
		blob = candidate
	}
	nextTCP, err := xrayTCPLaunchCheck(blob)
	if err != nil {
		return false
	}

	// The api port is install-time identity and identical across inbounds; the
	// renderer emits one management inbound for the whole core.
	cfg := inbounds[0].withDefaults()
	cctx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	defer cancel()
	server := fmt.Sprintf("--server=127.0.0.1:%d", cfg.ApiPort)

	// Close the previous credential before removing it in the core.
	// A failed live operation can then only leave this path closed.
	if change.prev != nil && change.next != nil && (change.next.ID != change.prev.ID || change.next.Inbounds != change.prev.Inbounds) {
		for _, p := range paths {
			if p.owner == change.prev.Email {
				p.bind(xrayClient{})
			}
		}
	}

	// Two kinds of inbound, two ways to change who is on them. vless, trojan
	// and vmess are user managers and take adu/rmu. socks and http are not
	// (Xray-core v26.3.27 proxy/proxy.go:77), so they are replaced whole. Asking
	// adu to cover them would come back short of "Added N" and send every user
	// change on the node into a restart, dropping every vless session on it.
	managed, plain := splitInbounds(inbounds)
	prev, next := change.prev, change.next
	// Per inbound, since a user may be on some of them only (A-022): off the
	// ones they leave, onto the ones they join. A changed id on an inbound they
	// stay on is the same pair, rmu of the old then adu of the new: adu alone
	// answers "already exists" for the email and falls into a restart.
	same := prev != nil && next != nil && prev.ID == next.ID && prev.Email == next.Email
	var leave, join []InboundConfig
	for _, in := range managed {
		was := prev != nil && prev.servesOn(in)
		is := next != nil && next.servesOn(in)
		if was && (!is || !same) {
			leave = append(leave, in)
		}
		if is && (!was || !same) {
			join = append(join, in)
		}
	}
	var priorPublication *sourcePublication
	if sourceGates != nil {
		priorPublication = sourceGates.supervisor.publication.Swap(nil)
		if !priorPublication.matches(cfgPath) {
			return false
		}
	}
	generationCurrent := func() bool {
		return sourceGates == nil || time.Now().Before(sourceDeadline) && proof.current(sourceGates.supervisor, lifetime)
	}
	if len(leave) > 0 && (!generationCurrent() || !a.liveManaged(cctx, run, binPath, server, liveRemove, leave, *prev)) {
		return false
	}
	if len(join) > 0 && (!generationCurrent() || !a.liveManaged(cctx, run, binPath, server, liveAdd, join, *next)) {
		return false
	}
	// socks/http, each replaced whole only when its own accounts changed.
	before := clientsBefore(clients, prev, next)
	for _, in := range plain {
		was := plainAccounts(usersFor(in, before))
		is := plainAccounts(usersFor(in, clients))
		if sameAccounts(was, is) {
			continue
		}
		if !generationCurrent() || !a.refreshPlainInbounds(cctx, run, binPath, server, []InboundConfig{in}, usersFor(in, clients), len(was) > 0, len(is) > 0) {
			return false
		}
	}
	// Only now, with the running core holding exactly this state. This blob is
	// never put through `xray -test`, and written ahead of the live call it went
	// to disk even when the call then failed: the next supervisor restart (a
	// crash, the memory watchdog) loaded it, and a config the core refuses took
	// the node dark (A-130, 22.10). Written after, it is what the core already
	// runs. A failed write falls back to the restart, which validates and writes.
	if sourceGates != nil {
		if !generationCurrent() || sourceGates.publishSourceRoster(cfgPath, blob, lifetime, proof, priorPublication) != nil || !generationCurrent() {
			return false
		}
		a.publishedTCP, a.tcpBatchWitness = nextTCP, nil
		return true
	}
	if cfgPath != "" {
		if err := writeConfig(cfgPath, blob); err != nil {
			a.logger.Warn("xray: user changed live, config write failed; falling back to restart", "err", err)
			return false
		}
	}
	a.entryLaunchMu.Lock()
	a.bindProfilePaths()
	a.entryLaunchMu.Unlock()
	a.publishedTCP, a.tcpBatchWitness = nextTCP, nil
	return true
}

// splitInbounds separates the inbounds adu/rmu can change from the ones that
// have to be replaced.
func splitInbounds(inbounds []InboundConfig) (managed, plain []InboundConfig) {
	for _, in := range inbounds {
		if in.isPlain() {
			plain = append(plain, in)
		} else {
			managed = append(managed, in)
		}
	}
	return managed, plain
}

// refreshPlainInbounds replaces each socks/http inbound in the running core
// with its new accounts: `api rmi <tag>`, then `api adi` with the same object
// the file on disk carries (userInboundEntry). No process restart, so no other
// inbound notices.
//
// The order is rmi first: adi of a tag that still listens would fail on the
// busy port. The gap between the two is a moment with the port closed, and
// Telegram reconnects through it; that is the whole cost, and it falls on the
// socks/http users of this node, not on its vless users.
//
// wasLive / isLive: whether the inbound exists in the running core before and
// after this change. An inbound with no accounts is not rendered (an http
// inbound without accounts is an open proxy), so the first account arrives as
// adi alone and the last one leaves as rmi alone.
//
// Any failure answers false, and the caller restarts the core from the file
// already on disk, which is the state this was trying to reach.
func (a *Adapter) refreshPlainInbounds(
	ctx context.Context,
	run RunCmdFunc,
	binPath, server string,
	plain []InboundConfig,
	clients []xrayClient,
	wasLive, isLive bool,
) bool {
	for _, in := range plain {
		cfg := in.withDefaults()
		if wasLive {
			out, err := runLiveOp(ctx, run, binPath, "api", "rmi", server, cfg.Tag)
			if err != nil {
				a.logger.Warn("xray api rmi failed; falling back to restart",
					"tag", cfg.Tag, "err", err, "out", strings.TrimSpace(string(out)))
				return false
			}
		}
		if !isLive {
			continue
		}
		data, err := json.Marshal(map[string]any{"inbounds": []any{userInboundEntry(cfg, clients)}})
		if err != nil {
			return false
		}
		tmp, err := os.CreateTemp("", "ice-xray-adi-*.json")
		if err != nil {
			return false
		}
		tmpPath := tmp.Name()
		_, werr := tmp.Write(data)
		cerr := tmp.Close()
		if werr != nil || cerr != nil {
			_ = os.Remove(tmpPath)
			return false
		}
		out, err := runLiveOp(ctx, run, binPath, "api", "adi", server, tmpPath)
		_ = os.Remove(tmpPath)
		if err != nil {
			a.logger.Warn("xray api adi failed; falling back to restart",
				"tag", cfg.Tag, "err", err, "out", strings.TrimSpace(string(out)))
			return false
		}
	}
	a.logger.Info("xray socks/http accounts replaced live (no restart)",
		"inbounds", len(plain), "accounts", len(plainAccounts(clients)))
	return true
}

// liveManaged is the adu/rmu half: every vless/trojan/vmess inbound, which xray
// can change in place.
func (a *Adapter) liveManaged(
	cctx context.Context,
	run RunCmdFunc,
	binPath, server string,
	op liveOp,
	inbounds []InboundConfig,
	target xrayClient,
) bool {
	switch op {
	case liveAdd:
		data, err := buildAduPayload(inbounds, target)
		if err != nil {
			return false
		}
		tmp, err := os.CreateTemp("", "ice-xray-adu-*.json")
		if err != nil {
			return false
		}
		tmpPath := tmp.Name()
		defer os.Remove(tmpPath)
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			return false
		}
		if err := tmp.Close(); err != nil {
			return false
		}
		out, err := runLiveOp(cctx, run, binPath, "api", "adu", server, tmpPath)
		if err != nil {
			a.logger.Warn("xray api adu failed; falling back to restart",
				"email", target.Email, "err", err, "out", strings.TrimSpace(string(out)))
			return false
		}
		// adu exits 0 even when it adds nobody (bad payload, per-user gRPC error).
		// Trust the "Added N user(s)" count, not the exit code, or a silent no-op
		// would skip the restart fallback and the user would never go live.
		//
		// The count must reach the number of inbounds: adding the user to two of
		// three would pass a >=1 check while leaving them unable to connect on the
		// third, and nothing would ever say so.
		if !liveOpSucceeded(out, "Added", len(inbounds)) {
			a.logger.Warn("xray api adu did not add the user on every inbound; falling back to restart",
				"email", target.Email, "inbounds", len(inbounds),
				"out", strings.TrimSpace(string(out)))
			return false
		}
		a.logger.Info("xray user added live (no restart)",
			"email", target.Email, "inbounds", len(inbounds))
		return true
	case liveRemove:
		// rmu takes ONE tag per call, so walk the inbounds. A user we failed to
		// remove anywhere is still connectable there, which is the whole point of
		// removing them - so any miss falls back to the restart.
		for _, in := range inbounds {
			tag := in.withDefaults().Tag
			out, err := runLiveOp(cctx, run, binPath, "api", "rmu", server, "-tag="+tag, target.Email)
			if err != nil {
				a.logger.Warn("xray api rmu failed; falling back to restart",
					"email", target.Email, "tag", tag, "err", err,
					"out", strings.TrimSpace(string(out)))
				return false
			}
			// Same as adu: rmu exits 0 even on a per-user failure (e.g. the inbound
			// isn't a live UserManager). A restart actually applies the removal.
			if !liveOpSucceeded(out, "Removed", 1) {
				a.logger.Warn("xray api rmu removed no user (exit 0); falling back to restart",
					"email", target.Email, "tag", tag, "out", strings.TrimSpace(string(out)))
				return false
			}
		}
		a.logger.Info("xray user removed live (no restart)",
			"email", target.Email, "inbounds", len(inbounds))
		return true
	default:
		return false
	}
}

// runLiveOp runs an `xray api` subcommand, retrying briefly on a process-level
// failure. Right after a restart xray is up (proc.Running()) but may not yet be
// listening on the loopback api port, so the first adu/rmu gets connection-
// refused; a short bounded retry rides out that window instead of falling back
// to a connection-dropping restart. The caller's context caps total time.
func runLiveOp(ctx context.Context, run RunCmdFunc, binary string, args ...string) ([]byte, error) {
	var out []byte
	var err error
	for attempt := 0; attempt < 6; attempt++ {
		out, err = run(ctx, binary, args...)
		if err == nil {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(250 * time.Millisecond):
		}
	}
	return out, err
}

// liveOpSucceeded parses xray's "<verb> N user(s) in total." summary line and
// reports whether N reached `want`. `xray api adu`/`rmu` print per-user errors
// but still exit 0, so the process exit code is not a success signal; the count
// is. verb is "Added" (adu) or "Removed" (rmu).
//
// `want` is the number of inbounds the operation covered: one adu call carries
// an entry per inbound, and a partial success there means the user is live on
// some of them and missing on the rest, silently.
func liveOpSucceeded(out []byte, verb string, want int) bool {
	if want < 1 {
		want = 1
	}
	s := string(out)
	idx := strings.Index(s, verb+" ")
	if idx < 0 {
		return false
	}
	rest := s[idx+len(verb)+1:]
	n, seen := 0, false
	for i := 0; i < len(rest) && rest[i] >= '0' && rest[i] <= '9'; i++ {
		n = n*10 + int(rest[i]-'0')
		seen = true
	}
	return seen && n >= want
}

// GetStats reports two things from xray's StatsService, read non-destructively
// (no -reset) over the loopback gRPC inbound so both stay cumulative and the
// panel deltas them against its own snapshots:
//
//   - Users[]: per-user cumulative counters for billing. Queried only when there
//     are tracked users.
//   - TotalBytesIn/Out: the node's inbound total (load), summed across all
//     inbounds except the api inbound. Queried whenever xray is up, even with no
//     tracked users, so a cascade exit node still reports the traffic it relayed
//     through a link-in inbound that has no per-user email.
//
// Degrades softly: config-only mode (no BinaryPath) or a failed query returns
// what it can rather than erroring, so one bad poll doesn't stall the panel's
// stats loop or corrupt user_traffic.
func (a *Adapter) GetStats() (*core.Stats, error) {
	a.mu.Lock()
	binary := a.cfg.BinaryPath
	apiPort := a.cfg.Inbound.ApiPort
	if apiPort == 0 {
		apiPort = 8080 // mirror withDefaults
	}
	users := make([]core.UserStats, 0, len(a.users))
	// socks/http counters are keyed by the login, not the id (see
	// xrayClient.Login); this is how they find their way back to the user.
	loginOf := make(map[string]string, len(a.users))
	for id, c := range a.users {
		users = append(users, core.UserStats{UserID: id})
		if c.Login != "" && c.Login != id {
			loginOf[id] = c.Login
		}
	}
	run := a.cfg.RunCmd
	proc := a.proc
	a.mu.Unlock()

	if binary == "" || run == nil {
		// Config-only mode: report tracked users with zero counters.
		return &core.Stats{Users: users}, nil
	}

	// No core running: there is nothing to ask, and asking anyway used to write
	// two WARN lines every 30 seconds, for as long as the core stayed down. On a
	// node waiting for its first config that is a permanent stream of warnings
	// about a state that is entirely normal, and on a node whose core really did
	// die it buries the one line that says why under thousands that do not.
	//
	// The counters are cumulative and read non-destructively, so skipping a poll
	// loses nothing: the next successful one reports the same totals.
	if proc == nil || !proc.Running() {
		a.logger.Debug("xray GetStats: core not running, skipping the query", "users", len(users))
		return &core.Stats{Users: users}, nil
	}

	ctx := context.Background()

	// Per-user counters (billing). N2: skip the fork when there are no tracked
	// users, a drained node otherwise paid a statsquery exec every poll for an
	// empty result.
	out := make([]core.UserStats, 0, len(users))
	var userIn, userOut int64
	if len(users) > 0 {
		counters, err := queryUserStats(ctx, run, binary, apiPort)
		if err != nil {
			// No per-user rows this poll, not zero-counter rows: those would
			// read as a cumulative drop to 0 and re-baseline the panel's
			// per-user snapshots, spiking each user's quota on recovery. And
			// said as NoData (A-163), so the panel leaves this core's snapshots
			// alone instead of reading the missing rows as nothing.
			a.logger.Warn("xray GetStats: user statsquery failed, no data this poll", "err", err)
			return &core.Stats{NoData: true, Cumulative: true}, nil
		}
		for _, u := range users {
			c := counters[u.UserID]
			// The same person through a socks/http door: a second counter
			// under their login, added to the first.
			if login, ok := loginOf[u.UserID]; ok {
				viaLogin := counters[login]
				c.UplinkBytes += viaLogin.UplinkBytes
				c.DownlinkBytes += viaLogin.DownlinkBytes
			}
			out = append(out, core.UserStats{UserID: u.UserID, BytesIn: c.UplinkBytes, BytesOut: c.DownlinkBytes})
			userIn += c.UplinkBytes
			userOut += c.DownlinkBytes
		}
	}

	// Node load = inbound total (counts a cascade link-in inbound that the
	// per-user query can't see). Queried even with zero tracked users.
	totalIn, totalOut, inErr := queryInboundStats(ctx, run, binary, apiPort)
	if inErr != nil {
		// Fall back to the per-user cumulative sum so a transient inbound-query
		// failure doesn't report a spurious zero node total, which the panel
		// would read as a counter reset and then spike on recovery.
		a.logger.Warn("xray GetStats: inbound statsquery failed, using per-user sum for node total", "err", inErr)
		totalIn, totalOut = userIn, userOut
	}

	return &core.Stats{
		Users:         out,
		TotalBytesIn:  totalIn,
		TotalBytesOut: totalOut,
		// Non-destructive read (no -reset): Users[] and the inbound total are
		// cumulative, so the panel computes deltas against its snapshots.
		Cumulative: true,
		Lingering:  a.lingering(ctx, run, binary, apiPort, users, loginOf),
	}, nil
}

// lingering (A-218): the emails with open connections that this core no
// longer holds, by id or by socks/http login. rmu takes a user off an inbound
// and leaves their open connections running (xray 26.3.27, checked live
// 22.10), and restarting the core for them would cut everybody (P6), so the
// panel is told instead. Nil when the query fails: not known, not "nobody".
func (a *Adapter) lingering(ctx context.Context, run RunCmdFunc, binary string, apiPort int, users []core.UserStats, loginOf map[string]string) []core.LingeringUser {
	online, err := queryOnlineEmails(ctx, run, binary, apiPort)
	if err != nil {
		a.logger.Warn("xray GetStats: online query failed, lingering sessions not known this poll", "err", err)
		return nil
	}
	held := make(map[string]bool, len(users)+len(loginOf))
	for _, u := range users {
		held[u.UserID] = true
	}
	for _, login := range loginOf {
		held[login] = true
	}
	out := []core.LingeringUser{}
	for _, email := range online {
		if held[email] {
			continue
		}
		n, err := queryOnlineSessions(ctx, run, binary, apiPort, email)
		if err != nil {
			a.logger.Warn("xray GetStats: online count failed, lingering sessions not known this poll", "err", err)
			return nil
		}
		if n > 0 {
			out = append(out, core.LingeringUser{Email: email, Sessions: n})
		}
	}
	return out
}

// Healthy reports whether the subprocess is running. In config-only mode
// (no BinaryPath) the adapter is considered healthy as soon as Start has
// successfully written the config.
func (a *Adapter) Healthy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.started {
		return false
	}
	if a.cfg.BinaryPath == "" {
		return true
	}
	return a.proc != nil && a.proc.Running()
}

// xrayInboundCfgWire mirrors `XrayInboundCfg` in packages/shared/src/transport.ts.
// Field tags match the wire JSON the panel sends via /applyInbounds.
type xrayInboundCfgWire struct {
	// Which inbound this config is. The panel sends the binding id; it is
	// stable for the life of the inbound, which matters because traffic
	// counters end up tagged with it.
	//
	// Read but not yet acted on: the adapter still holds exactly one inbound
	// (see cfg.Inbound), so a second push overwrites the first. Keying the
	// stored inbounds on this is the next step, and it has to land in one
	// piece - a half-done version renders a config xray rejects, which takes
	// the whole core down rather than one inbound.
	//
	// Empty from a pre-multi-inbound panel; treated as "the single inbound".
	InboundID          string   `json:"inboundId"`
	RealityDest        string   `json:"realityDest"`
	RealityServerNames []string `json:"realityServerNames"`
	RealityShortIDs    []string `json:"realityShortIds"`
	RealityPrivateKey  string   `json:"realityPrivateKey"`
	RealityPublicKey   string   `json:"realityPublicKey"`
	Flow               string   `json:"flow"`
	Fingerprint        string   `json:"fingerprint"`
	Network            string   `json:"network"`
	Path               string   `json:"path,omitempty"`
	Host               string   `json:"host,omitempty"`
	ServiceName        string   `json:"serviceName,omitempty"`
	// B3: extra xray knobs. Defaults (0 / "" / false) render identically to
	// pre-B3 configs, so omitting them keeps existing nodes byte-stable.
	RealityXver        int `json:"realityXver,omitempty"`
	RealityMaxTimeDiff int `json:"realityMaxTimeDiff,omitempty"`
	// G: throttle unverified REALITY fallback (probe) connections. 0 = off,
	// renders byte-identically to pre-G configs (omitempty).
	RealityLimitFallbackUploadBytesPerSec   int    `json:"realityLimitFallbackUploadBytesPerSec,omitempty"`
	RealityLimitFallbackDownloadBytesPerSec int    `json:"realityLimitFallbackDownloadBytesPerSec,omitempty"`
	TLSRejectUnknownSni                     bool   `json:"tlsRejectUnknownSni,omitempty"`
	XhttpMode                               string `json:"xhttpMode,omitempty"`
	XhttpPaddingBytes                       string `json:"xhttpPaddingBytes,omitempty"`
	GrpcMultiMode                           bool   `json:"grpcMultiMode,omitempty"`
	// Bk-170: the inbound's socket options, see InboundConfig. Absent or null
	// selects the XHTTP server defaults or omits the option on other transports.
	TCPUserTimeout       *int `json:"tcpUserTimeout,omitempty"`
	TCPKeepAliveIdle     *int `json:"tcpKeepAliveIdle,omitempty"`
	TCPKeepAliveInterval *int `json:"tcpKeepAliveInterval,omitempty"`
	// Slice 24c part 3, controls inbound `protocol` (vless vs trojan) and
	// `settings.clients` shape. Empty/missing → vless (back-compat).
	Subprotocol string `json:"subprotocol,omitempty"`
	// Stream security: "reality" (default/empty), "none" (plain transport,
	// CDN-fronted), or "tls" (node-terminated TLS with the operator's cert).
	// Reality* fields may be empty for "none"/"tls".
	Security      string `json:"security,omitempty"`
	TLSServerName string `json:"tlsServerName,omitempty"`
	TLSCert       string `json:"tlsCert,omitempty"`
	TLSKey        string `json:"tlsKey,omitempty"`
	// K9-B: REALITY mode: "" / "steal-others" (default) or "self-steal".
	// self-steal makes the node run a local TLS fallback and point dest at it
	// (see selfsteal.go), fixing the SNI-IP mismatch that RU-DPI detects.
	RealityMode string `json:"realityMode,omitempty"`
	// G1: realistic fallback. When set (and mode is self-steal), the local TLS
	// fallback reverse-proxies probe requests to this real site instead of the
	// stub landing page (see selfsteal.go). Empty = static landing (default).
	RealityFallbackUpstream string `json:"realityFallbackUpstream,omitempty"`
	// C3: cascade chaining fragments for this node's hop (link-in inbound,
	// link-out outbound, routing rules). Generated panel-side by
	// buildCascadeConfigs; nil/missing for plain (non-cascade) nodes.
	Cascade *CascadeFragments `json:"cascade,omitempty"`

	// Warp is the optional Cloudflare WARP egress (per-node v1). nil/absent =
	// direct egress. Reuses the config.go WarpConfig type (json-tagged).
	Warp *WarpConfig `json:"warp,omitempty"`
}

// ApplyInbound parses the panel-pushed Xray config, swaps it into the live
// adapter's InboundConfig, and regenerates+restarts xray. Idempotent: if the
// new InboundConfig is byte-identical to the current one, no restart fires.
//
// The wire shape is XrayInboundCfg in packages/shared/src/transport.ts. We
// keep the parse local here so the adapter owns its protocol's contract,
// the dispatcher in server.go only routes raw JSON by protocol name.
func (a *Adapter) ApplyInbound(port int, rawCfg json.RawMessage) error {
	return a.ApplyIdentifiedInbound("", port, rawCfg)
}

// ApplyIdentifiedInbound binds the dispatcher scope to the actual Xray
// listener, while accepting older configs that omit the inner binding ID.
func (a *Adapter) ApplyIdentifiedInbound(id string, port int, rawCfg json.RawMessage) error {
	var wire xrayInboundCfgWire
	if err := json.Unmarshal(rawCfg, &wire); err != nil {
		return fmt.Errorf("xray ApplyInbound: parse cfg: %w", err)
	}
	if id != "" {
		if wire.InboundID != "" && wire.InboundID != id {
			return errors.New("xray ApplyInbound: binding identity mismatch")
		}
		wire.InboundID = id
	}
	// REALITY needs a private key; "none" (plain) and "tls" (own cert) do not.
	if (wire.Security == "" || wire.Security == "reality") && wire.RealityPrivateKey == "" {
		return fmt.Errorf("xray ApplyInbound: realityPrivateKey is required for REALITY security")
	}

	// Serialize the candidate, its publication and any refusal rollback with
	// other inbound changes. User and lease state are never rolled back here.
	a.restartMu.Lock()
	defer a.restartMu.Unlock()

	// Wave-14 C1: port now flows from the panel binding into REALITY's
	// listen port. Pre-wave port was install-time only and admin port
	// changes from the UI were silently dropped. Fallback chain:
	//   panel-pushed port → install-time ListenPort → 443 (withDefaults).
	effectivePort := port
	if effectivePort == 0 {
		effectivePort = a.cfg.Inbound.ListenPort
	}

	newInbound := InboundConfig{
		Tag:                     a.cfg.Inbound.Tag,        // keep existing tag - not in wire
		ListenHost:              a.cfg.Inbound.ListenHost, // install-time identity
		ListenPort:              effectivePort,            // panel-pushed wins, install-time fallback
		ApiPort:                 a.cfg.Inbound.ApiPort,    // install-time identity (slice 24c stats)
		RealityDest:             wire.RealityDest,
		RealityServerNames:      wire.RealityServerNames,
		RealityPrivateKey:       wire.RealityPrivateKey,
		RealityShortIDs:         wire.RealityShortIDs,
		Flow:                    wire.Flow,
		Network:                 wire.Network,
		Path:                    wire.Path,
		HostHeader:              wire.Host,
		ServiceName:             wire.ServiceName,
		Subprotocol:             wire.Subprotocol,
		Security:                wire.Security,
		TLSServerName:           wire.TLSServerName,
		TLSCert:                 wire.TLSCert,
		TLSKey:                  wire.TLSKey,
		RealityMode:             wire.RealityMode,
		RealityFallbackUpstream: wire.RealityFallbackUpstream,
		// B3: extra xray knobs (REALITY xver/maxTimeDiff, TLS rejectUnknownSni,
		// XHTTP mode/padding, gRPC multiMode). Zero-values render as before.
		RealityXver:        wire.RealityXver,
		RealityMaxTimeDiff: wire.RealityMaxTimeDiff,
		// G: probe-resistance fallback rate-limit (bytes/sec, 0 = off).
		RealityLimitFallbackUploadBytesPerSec:   wire.RealityLimitFallbackUploadBytesPerSec,
		RealityLimitFallbackDownloadBytesPerSec: wire.RealityLimitFallbackDownloadBytesPerSec,
		TLSRejectUnknownSni:                     wire.TLSRejectUnknownSni,
		XhttpMode:                               wire.XhttpMode,
		XhttpPaddingBytes:                       wire.XhttpPaddingBytes,
		GrpcMultiMode:                           wire.GrpcMultiMode,
		Warp:                                    wire.Warp,
	}
	// Null clears a profile override. An explicit zero must not compare equal
	// to the inherited default and take the no-op path before the render.
	for _, option := range []struct {
		name          string
		value, target *int
	}{
		{"tcpUserTimeout", wire.TCPUserTimeout, &newInbound.TCPUserTimeout},
		{"tcpKeepAliveIdle", wire.TCPKeepAliveIdle, &newInbound.TCPKeepAliveIdle},
		{"tcpKeepAliveInterval", wire.TCPKeepAliveInterval, &newInbound.TCPKeepAliveInterval},
	} {
		if option.value != nil {
			if *option.value == 0 && isXHTTP(wire.Network) {
				return fmt.Errorf("XHTTP streamSettings.sockopt.%s must not be zero", option.name)
			}
			*option.target = *option.value
		}
	}
	// Before it is stored: an inbound the render would refuse must not sit in
	// the map, or every later render of this core fails on it and the inbounds
	// that are fine go down with it.
	if err := newInbound.validateSubprotocol(); err != nil {
		return err
	}

	// Multi-inbound: an identified inbound lives in the map under its own id, so
	// a second one ADDS rather than replaces. Its tag has to be unique inside
	// the core, and stable across pushes because traffic counters carry it, so
	// it is derived from that same id.
	//
	// No id (older panel) keeps the legacy single-inbound behaviour untouched.
	key := wire.InboundID
	if key != "" {
		newInbound.Tag = inboundTagFor(key, newInbound.Tag)
		newInbound.ID = key
	}

	a.mu.Lock()
	// Idempotency check, same config → noop (inboundEqual, whole struct).
	// C3: a cascade change alone (same inbound) must still trigger a restart,
	// so factor the cascade fragments into the gate.
	//
	// Unless this push brought the cascade at the NODE level: then the copy on
	// the inbound is not ours to read, and comparing against it would make every
	// push look like a change and restart the core for nothing.
	fromNode := a.cascadeFromNode
	if len(a.sourceLeases) != 0 && !fromNode && wire.Cascade != nil {
		a.mu.Unlock()
		return errSourceTopology
	}
	for id := range a.sourceLeases {
		if key == a.users[id].Inbounds && !validSourceInbound(newInbound, key) {
			a.mu.Unlock()
			return errSourceTopology
		}
	}
	unchanged := fromNode || cascadeEqual(a.cascade, wire.Cascade)
	prev, had := a.inbounds[key]
	prevLegacy, prevCascade := a.cfg.Inbound, a.cascade
	// Two self-steal inbounds naming one host with different pages behind it
	// cannot share the fallback (A-129): refused before it is stored.
	if newInbound.RealityMode == selfStealModeValue && key != "" {
		others := make([]InboundConfig, 0, len(a.inbounds)+1)
		for id, in := range a.inbounds {
			if id != key {
				others = append(others, in)
			}
		}
		if err := selfStealConflict(append(others, newInbound)); err != nil {
			a.mu.Unlock()
			return fmt.Errorf("xray ApplyInbound: %w", err)
		}
	}
	if key == "" {
		unchanged = unchanged && inboundEqual(a.cfg.Inbound, newInbound)
	} else {
		unchanged = unchanged && had && inboundEqual(prev, newInbound)
	}
	unchanged = unchanged && cascadeEqual(a.appliedEntry, a.cascade)
	_, kept := a.tcpBatchKeep[key]
	deferRecovery := key != "" && kept && a.tcpBatchRetiring && a.publishedTCP != nil
	if unchanged && (a.configPublished || deferRecovery) {
		a.mu.Unlock()
		ctx := context.Background()
		if a.configPublished && a.publishedTCPReady(ctx, newInbound.withDefaults().Tag, true) {
			a.logger.Info("xray ApplyInbound: config unchanged, skipping restart")
			return nil
		}
		// The candidate is already stored. Recover the current drawing
		// without copying an older cascade or taking the live routing path.
		a.configPublished = false
		if deferRecovery {
			// Retain removes the excluded listeners and credentials before
			// the recovery launch. Quiesce the old supervisor once so that
			// its backoff retry cannot reopen the excluded listeners.
			if !a.tcpBatchDeferred {
				a.tcpBatchDeferred = true
				return a.Stop(ctx)
			}
			return nil
		}
		return a.regenerateLocked(ctx)
	}
	if key == "" {
		a.cfg.Inbound = newInbound
	} else {
		a.inbounds[key] = newInbound
	}
	// The transitional copy, read only when the node level said nothing. This is
	// also how a cascade gets REMOVED in both worlds: the panel that dropped it
	// sends neither, so the assignment below clears it.
	if !fromNode {
		a.cascade = wire.Cascade
	}
	count := len(a.inbounds)
	a.mu.Unlock()
	a.logger.Info("xray ApplyInbound: config changed, regenerating and restarting",
		"inboundId", key, "inboundsHeld", count,
		"sni", wire.RealityServerNames, "shortIds", len(wire.RealityShortIDs))

	// Use background context for the restart, the request that triggered
	// this call may have a short deadline and we want xray to keep coming
	// back up even if the caller times out.
	err := a.regenerateLocked(context.Background())
	if !isRefused(err) {
		return err
	}
	// The core never saw it, so memory goes back to what the core runs. Only
	// what this call put there: a newer push for the same inbound is not ours
	// to undo.
	a.mu.Lock()
	if key == "" {
		if inboundEqual(a.cfg.Inbound, newInbound) {
			a.cfg.Inbound = prevLegacy
		}
	} else if cur, ok := a.inbounds[key]; ok && inboundEqual(cur, newInbound) {
		if had {
			a.inbounds[key] = prev
		} else {
			delete(a.inbounds, key)
		}
	}
	if !fromNode && a.cascade == wire.Cascade {
		a.cascade = prevCascade
	}
	a.mu.Unlock()
	return err
}

// inboundEqual compares the whole struct, so a field added to InboundConfig is
// in the comparison without anyone remembering to list it (A-027: eight fields
// were left out of a hand-written list, and a change to any of them was taken
// for "no change" and never reached the core).
func inboundEqual(a, b InboundConfig) bool {
	return reflect.DeepEqual(a.forCompare(), b.forCompare())
}

// inboundCompareExempt names the fields inboundEqual leaves out, with why.
// The guard test reads it, so a field goes out of the comparison only here.
var inboundCompareExempt = map[string]string{
	// The node's stats port, not the inbound's: every push copies it from the
	// install-time config, and one port serves all inbounds of the core.
	"ApiPort": "node level",
}

// forCompare is the copy inboundEqual compares: the exempt fields zeroed, and
// an empty list the same as an absent one, as the hand-written comparison had
// it (the panel may send [] where the install-time config has nothing).
func (c InboundConfig) forCompare() InboundConfig {
	// Compare the effective Xray settings, not the spelling on the wire. The
	// renderer supplies these defaults, so an omitted field and its explicit
	// default must not restart a live core when a repeated push is re-encoded.
	c = c.withDefaults()
	if c.Network == "raw" {
		c.Network = ""
	}
	if c.Path == "/" {
		c.Path = ""
	}
	if c.Security == "reality" {
		c.Security = ""
	}
	if c.Subprotocol == "vless" {
		c.Subprotocol = ""
	}
	c.ApiPort = 0
	c.RealityServerNames = nilIfEmpty(c.RealityServerNames)
	c.RealityShortIDs = nilIfEmpty(c.RealityShortIDs)
	if c.Warp != nil {
		w := *c.Warp
		w.Address = nilIfEmpty(w.Address)
		w.Reserved = nilIfEmpty(w.Reserved)
		c.Warp = &w
	}
	return c
}

func nilIfEmpty[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	return s
}

// dnsEqual reports whether two resolver settings are the same, so a push that
// repeats one skips the restart. nil == nil, and comparison is on the rendered
// form because the structs carry slices.
func dnsEqual(a, b *dto.DnsCfg) bool {
	if a == nil || b == nil {
		return a == b
	}
	same, err := sameDns(a, b)
	if err != nil {
		return false
	}
	return same
}

// cascadeEqual reports whether two cascade fragment sets are byte-identical, so
// ApplyInbound can skip a restart when neither the inbound nor the cascade
// changed. nil == nil; nil != non-nil.
func cascadeEqual(a, b *CascadeFragments) bool {
	if a == nil || b == nil {
		return a == b
	}
	return rawSliceEqual(a.Inbounds, b.Inbounds) &&
		rawSliceEqual(a.Outbounds, b.Outbounds) &&
		rawSliceEqual(a.RoutingRules, b.RoutingRules) &&
		bytes.Equal(a.Observatory, b.Observatory) &&
		rawSliceEqual(a.Balancers, b.Balancers)
}

func rawSliceEqual(a, b []json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

// refusedError is a regenerateAndRestart that stopped before touching anything:
// the render or `xray -test` said no, so the disk and the running process still
// hold the last config the core accepted. The caller that stored the change
// takes it back on this error and only on this one; a failure after the write
// (a process that would not start) leaves the new config on disk, and memory
// has to keep matching it.
//
// A-130, 22.10: the inbound -test refused stayed in the map, and every later
// adu/rmu named its tag, which the running core does not have.
type refusedError struct{ err error }

func (e *refusedError) Error() string { return e.err.Error() }
func (e *refusedError) Unwrap() error { return e.err }

func isRefused(err error) bool {
	var r *refusedError
	return errors.As(err, &r)
}

var errXrayTCPReady = errors.New("Xray child did not confirm its TCP listeners")

type xrayTCPCheck struct {
	requires func(tag string) bool
	observe  func(ctx context.Context, proc *subprocess.Subprocess, wait bool) *xrayTCPWitness
}

type xrayTCPWitness struct {
	proc   *subprocess.Subprocess
	pid    int
	ownsFD func(tag string) bool
}

func (w *xrayTCPWitness) current(proc *subprocess.Subprocess, tag string) bool {
	return w != nil && proc != nil && w.proc == proc && proc.PID() == w.pid && w.ownsFD(tag) &&
		proc.Running() && proc.PID() == w.pid
}

// Caller holds restartMu. entryLaunchMu makes the observation and the no-op
// decision indivisible with respect to a concurrent Adapter.Stop.
func (a *Adapter) publishedTCPReady(ctx context.Context, tag string, reuse bool) bool {
	if a.publishedTCP == nil {
		return true
	}
	a.entryLaunchMu.Lock()
	defer a.entryLaunchMu.Unlock()
	a.mu.Lock()
	proc, lifetime := a.proc, a.procLifetime
	a.mu.Unlock()
	if a.entryHalted || proc == nil || lifetime == nil || lifetime.Err() != nil {
		return false
	}
	if reuse && len(a.tcpBatchKeep) > 0 && a.tcpBatchWitness.current(proc, tag) && a.tcpSourceCurrent(lifetime) && lifetime.Err() == nil {
		return true
	}
	witness := a.publishedTCP.observe(ctx, proc, false)
	if reuse && len(a.tcpBatchKeep) > 0 {
		a.tcpBatchWitness = witness
	}
	return witness.current(proc, tag) && a.tcpSourceCurrent(lifetime) && lifetime.Err() == nil
}

func (a *Adapter) tcpSourceCurrent(lifetime context.Context) bool {
	gates := a.sourceGates
	return gates == nil || gates.generation.current(gates.supervisor, lifetime)
}

func (a *Adapter) applyRoutingWithTCPCheck(ctx context.Context, blob []byte, apiPort int, geo string, old, next profilePaths, nextTCP *xrayTCPCheck) (bool, error) {
	if a.publishedTCP == nil && nextTCP == nil {
		return a.applyRoutingLive(ctx, blob, apiPort, geo, old, next)
	}
	a.entryLaunchMu.Lock()
	defer a.entryLaunchMu.Unlock()
	a.mu.Lock()
	proc, lifetime := a.proc, a.procLifetime
	a.mu.Unlock()
	if a.entryHalted || proc == nil || lifetime == nil || lifetime.Err() != nil {
		a.configPublished = false
		return false, nil
	}
	pid := proc.PID()
	if pid == 0 || a.publishedTCP != nil && a.publishedTCP.observe(ctx, proc, false) == nil || proc.PID() != pid {
		a.configPublished = false
		return false, nil
	}
	live, err := a.applyRoutingLive(ctx, blob, apiPort, geo, old, next)
	if err != nil || !live {
		return live, err
	}
	if nextTCP != nil && nextTCP.observe(ctx, proc, false) == nil || !proc.Running() || proc.PID() != pid || lifetime.Err() != nil {
		a.configPublished = false
		return false, nil
	}
	return true, nil
}

// regenerateAndRestart renders the current users-map to ConfigPath and
// (re)starts the xray subprocess. Bug #1: it must NOT be called with a.mu
// held. restartMu serializes restarts; a.mu is taken only for the fast
// snapshot of state and the final proc swap, so Healthy()/GetStats never
// block behind the multi-second Stop/Start.
func (a *Adapter) regenerateAndRestart(ctx context.Context) (retErr error) {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	return a.regenerateLocked(ctx)
}

func (a *Adapter) regenerateLocked(ctx context.Context) error {
	if a.tcpBatchDeferred {
		return &refusedError{errors.New("Xray recovery is waiting for inbound retention")}
	}
	for {
		err := a.regenerateSourceSnapshot(ctx)
		if !isRefused(err) {
			a.configPublished = err == nil && a.cfg.ConfigPath != ""
		}
		if err != errExpiredSourceDrawing {
			return err
		}
		// At least one lease in the snapshot elapsed while rendering. Rebuild
		// from the surviving grants instead of failing their caller's change.
	}
}

func (a *Adapter) regenerateSourceSnapshot(ctx context.Context) (retErr error) {
	// A-232: the policy report of THIS render, kept only once the render is in
	// force (accepted by xray and applied); a refused one leaves the last.
	var report *dto.PolicyDrawn
	var appliedEntry *CascadeFragments
	var appliedPolicy []dto.NodePolicyRule
	var router [32]byte
	var deadline time.Time
	var checkLaunch *xrayTCPCheck
	defer func() {
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			retErr = errExpiredSourceDrawing
			return
		}
		if retErr != nil {
			return
		}
		a.publishedTCP, a.tcpBatchWitness = checkLaunch, nil
		if report == nil {
			return
		}
		report.RenderedAt = time.Now().UTC().Format(time.RFC3339)
		a.mu.Lock()
		a.policyDrawn = report
		a.appliedEntry, a.appliedEntryPolicy, a.appliedRouter = appliedEntry, appliedPolicy, router
		a.mu.Unlock()
	}()

	// Snapshot the inputs under a.mu (fast), then do all IO with a.mu free.
	a.mu.Lock()
	a.pruneExpiredSourcesLocked(time.Now())
	clients := sortedClients(a.users)
	sourceGrants := len(a.sourceLeases) != 0
	gateSources := len(a.sourceLeases) > 1
	for _, lease := range a.sourceLeases {
		gateSources = gateSources && lease.revision > 0
	}
	deadline = a.firstSourceDeadlineLocked()
	if a.chainHolds && sourceGrants {
		a.mu.Unlock()
		return &refusedError{errSourceTopology}
	}
	inbound := a.cfg.Inbound
	cascade := a.cascade
	policy := a.policy
	dns := a.dns
	geo := a.geo
	cfgPath := a.cfg.ConfigPath
	binPath := a.cfg.BinaryPath
	run := a.cfg.RunCmd
	memLimit := a.cfg.MemoryLimitBytes
	// Panel-pushed inbounds, in a deterministic order: the map is keyed by id,
	// so sort the keys. Without this the rendered config would differ between
	// identical states and every push would look like a change.
	ids := make([]string, 0, len(a.inbounds))
	for id := range a.inbounds {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	pushed := make([]InboundConfig, 0, len(ids))
	for _, id := range ids {
		pushed = append(pushed, a.inbounds[id])
	}
	a.mu.Unlock()
	launched := false
	var sourceClock *sourceProcessClock
	if !deadline.IsZero() {
		// The earliest included lease caps the validator and child. Subprocess
		// also passes this context to every supervisor retry. Cancellation
		// kills the Linux process group without either management lock.
		ctx, sourceClock = newSourceProcessClock(ctx, deadline)
		defer func() {
			if !launched {
				sourceClock.stop()
			}
		}()
	}

	// The install-time inbound is used only while the panel has pushed nothing
	// identified - and only if it is actually usable. A node installed empty
	// (everything arrives from the panel, which is the normal case now) has no
	// REALITY key there, so falling back to it renders nothing at all: the
	// render fails, the previous config stays on disk, and the core keeps
	// serving inbounds the operator has deleted. Seen in the field 2026-08-10
	// when the last inbound was removed.
	//
	// With nothing to serve, that is what we render: no user inbounds, just the
	// management one. "Serves nobody" is a state, not an error.
	if len(pushed) == 0 && inbound.RealityPrivateKey != "" {
		pushed = []InboundConfig{inbound}
	}
	var torrentWebhook string
	if len(pushed) > 0 && binPath != "" {
		torrentWebhook = a.ensureTorrentSocket()
	}
	blob, err := renderMultiConfigInto(pushed, clients, cascade, inbound.withDefaults().ApiPort, policy, dns, torrentWebhook, &report)
	if err != nil {
		report = nil
		return &refusedError{fmt.Errorf("render xray config: %w", err)}
	}

	a.entryLaunchMu.Lock()
	prior, priorSources, epoch := a.profilePaths, a.sourceGates, a.profileEpoch
	a.entryLaunchMu.Unlock()
	var sourceGates *sourceGateDrawing
	if gateSources && binPath != "" && cfgPath != "" && runtime.GOOS == "linux" && a.CoreVersion() == "26.3.27" {
		sourceGates, err = renderSourceGates(blob, pushed, clients)
		if err != nil {
			return &refusedError{err}
		}
		blob = sourceGates.published
		defer func() {
			if !launched {
				sourceGates.close()
			}
		}()
	}
	var paths profilePaths
	if binPath != "" && cascadeDrawingOf(cascade) == dto.PolicyDrawingHandover {
		blob, paths, err = a.profileTCPConfig(blob, prior)
		if err != nil {
			return &refusedError{err}
		}
	}
	if len(paths)+len(prior) > 0 {
		defer func() {
			a.entryLaunchMu.Lock()
			defer a.entryLaunchMu.Unlock()
			if retErr != nil || epoch != a.profileEpoch || a.entryHalted {
				paths.retireExcept(prior)
				if retErr == nil {
					retErr = errProfileTCP
				}
				return
			}
			a.profilePaths = paths
			a.bindProfilePaths()
			prior.retireExcept(paths)
		}()
	}

	// Ask the core before replacing anything. A config it rejects is refused
	// WHOLE, so writing one over a working config turns a serving node into a
	// dark one, and the agent then burns its restart budget proving it. Failing
	// here instead leaves the running core untouched and hands the reason back
	// to the panel, which is the only place an operator will see it.
	if err := validateConfig(ctx, run, binPath, blob); err != nil {
		if sourceGates != nil {
			return &refusedError{errSourceGate}
		}
		a.logger.Error("xray refused the new config, keeping the running one",
			"err", err, "inbounds", len(pushed), "users", len(clients))
		return &refusedError{fmt.Errorf("validate xray config: %w", err)}
	}

	if cascade != nil {
		appliedEntry, appliedPolicy = cascade, policy
		router, err = entryRouterHash(blob)
		if err != nil {
			return err
		}
	}
	if binPath != "" && (len(pushed) > 0 || cascade != nil) {
		checkLaunch, err = xrayTCPLaunchCheck(blob)
		if err != nil {
			return &refusedError{err}
		}
	}

	// Only the routing changed (a policy rule, a cascade's entry rules): handed
	// to the running core, no restart, open connections keep going (A-134).
	// adrules clears the old router first. During that window a personal
	// client could take the default Direct route if the replacement failed.
	// After an uncertain publication the file may already contain the new
	// listeners while the live core still runs the old drawing.
	if !sourceGrants && priorSources == nil && a.configPublished {
		if live, err := a.applyRoutingWithTCPCheck(ctx, blob, inbound.withDefaults().ApiPort, geo, prior, paths, checkLaunch); err != nil {
			return err
		} else if live {
			a.mu.Lock()
			a.markTorrentSourceLocked(pushed, torrentWebhook)
			a.mu.Unlock()
			return nil
		}
	}
	var previous *subprocess.Subprocess
	if (!deadline.IsZero() || priorSources != nil) && binPath != "" {
		// Stop even a backing-off ordinary supervisor before publishing a
		// personal config. It would otherwise reload this path without a cap.
		previous, err = a.stopBeforeSourcePublish(ctx, epoch, len(pushed) > 0 || cascade != nil)
		if err != nil {
			return err
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return errExpiredSourceDrawing
		}
	}

	if cfgPath != "" {
		if err := writeConfig(cfgPath, blob); err != nil {
			a.retireStoppedSourceGates(previous, priorSources, epoch)
			return err
		}
	}

	if binPath == "" {
		// Config-only mode: nothing more to do.
		a.mu.Lock()
		a.started = true
		a.geoRunning = geo
		a.mu.Unlock()
		a.logger.Info("xray config written (config-only mode)", "users", len(clients))
		return nil
	}

	// Nothing to serve at all, no inbound and no cascade leg: the config above
	// is on disk (so it says what is true), and no process runs it. It used to
	// run on the management inbound alone, so a node whose xray hosts were all
	// removed kept an xray alive that served nobody, and a --remove of xray was
	// refused for a core that had nothing to do. The next inbound or cascade
	// brings it back through this same function.
	if len(pushed) == 0 && cascade == nil {
		a.entryLaunchMu.Lock()
		defer a.entryLaunchMu.Unlock()
		a.mu.Lock()
		old, ss := a.proc, a.selfSteal
		clock := a.sourceClock
		a.proc, a.selfSteal, a.started = nil, nil, false
		a.procLifetime = nil
		a.sourceClock = nil
		a.mu.Unlock()
		clock.stop()
		if ss != nil {
			if err := ss.stop(ctx); err != nil {
				a.logger.Warn("xray self-steal stop failed", "err", err)
			}
		}
		if old != nil && old != previous {
			if err := old.Stop(ctx); err != nil {
				a.logger.Warn("xray stop failed", "err", err)
			}
		}
		a.sourceGates.close()
		a.sourceGates = nil
		if old != nil {
			a.logger.Info("xray: nothing to serve (no inbound, no cascade), stopped")
		}
		return nil
	}

	// K9-B: bring the self-steal local TLS fallback in line with the inbounds'
	// REALITY mode BEFORE the xray swap, so REALITY's loopback dest
	// (127.0.0.1:8443) is already answering when xray comes back up. From the
	// set just rendered, not the install-time inbound (A-129).
	a.reconcileSelfSteal(ctx, pushed)

	// Keep ownership of the old relay ports until Stop has reaped the child.
	// Do not hold mu while waiting: the subprocess observer takes it.
	a.entryLaunchMu.Lock()
	defer a.entryLaunchMu.Unlock()
	if a.entryHalted || epoch != a.profileEpoch {
		return errors.New("interrupted entry cannot launch")
	}
	a.mu.Lock()
	old := a.proc
	oldClock := a.sourceClock
	a.mu.Unlock()
	if old != nil && old != previous {
		if err := old.Stop(ctx); err != nil {
			a.logger.Warn("xray stop failed during restart", "err", err)
		}
	}
	oldClock.stop()

	var proc *subprocess.Subprocess
	if sourceGates != nil {
		proc, err = a.startSourceSupervisor(sourceGates, Config{BinaryPath: binPath, ConfigPath: cfgPath, MemoryLimitBytes: memLimit}, ctx, deadline)
	} else {
		proc = subprocess.New(a.processConfig(binPath, cfgPath, memLimit))
		err = proc.Start(ctx)
	}
	if err == nil && checkLaunch != nil {
		if checkLaunch.observe(ctx, proc, true) == nil {
			err = errXrayTCPReady
		} else if sourceGates != nil && !sourceGates.generation.current(sourceGates.supervisor, ctx) {
			err = errSourceGate
		}
		if err != nil {
			// The new supervisor is still private. Reap it before releasing
			// any of the listener reservations or allowing another launch.
			return errors.Join(err, proc.Stop(ctx), a.stopLocked(ctx))
		}
	}
	if err != nil {
		a.mu.Lock()
		a.proc, a.procLifetime, a.sourceClock, a.started = nil, nil, nil, false
		a.mu.Unlock()
		// The old supervisor has finished Stop, and failed Start left no new
		// child. These old relay ports are no longer referenced by a process.
		a.sourceGates, a.profilePaths = nil, nil
		priorSources.close()
		prior.retireExcept(nil)
		return fmt.Errorf("start xray: %w", err)
	}
	launched = true
	a.mu.Lock()
	a.proc = proc
	a.procLifetime = ctx
	a.sourceClock = sourceClock
	a.markTorrentSourceLocked(pushed, torrentWebhook)
	a.started = true
	a.geoRunning = geo
	a.mu.Unlock()
	a.sourceGates = sourceGates
	if sourceGates != nil {
		for _, gate := range sourceGates.gates {
			gate.bind(gate.client)
		}
	}
	priorSources.close()
	a.logger.Info("xray (re)started", "users", len(clients))
	return nil
}

// stopBeforeSourcePublish keeps the current relay reservations until the
// previous core has exited, including a supervisor waiting to respawn.
func (a *Adapter) stopBeforeSourcePublish(ctx context.Context, epoch uint64, serving bool) (*subprocess.Subprocess, error) {
	a.entryLaunchMu.Lock()
	if serving && (a.entryHalted || epoch != a.profileEpoch) {
		a.entryLaunchMu.Unlock()
		return nil, errors.New("interrupted entry cannot launch")
	}
	a.mu.Lock()
	previous := a.proc
	a.mu.Unlock()
	var stopErr error
	if previous != nil {
		stopErr = previous.Stop(ctx)
	}
	a.entryLaunchMu.Unlock()
	if stopErr != nil {
		a.logger.Warn("xray stop failed during personal source restart", "err", stopErr)
	}
	return previous, nil
}

// Called after stopBeforeSourcePublish has waited for previous to exit.
// A competing Stop may already have cleared that drawing and its ports.
func (a *Adapter) retireStoppedSourceGates(previous *subprocess.Subprocess, drawing *sourceGateDrawing, epoch uint64) {
	if previous == nil || drawing == nil {
		return
	}
	a.entryLaunchMu.Lock()
	defer a.entryLaunchMu.Unlock()
	if a.profileEpoch != epoch || a.sourceGates != drawing {
		return
	}
	a.mu.Lock()
	owned := a.proc == previous
	a.mu.Unlock()
	if owned && !previous.Running() {
		a.sourceGates = nil
		drawing.close()
	}
}

// reconcileSelfSteal (K9-B) starts/stops/restarts the local TLS fallback so it
// matches the inbound's REALITY mode. Called from regenerateAndRestart under
// restartMu (so it can't race itself); a.mu only guards the field read/write,
// never held across the slow start/Shutdown.
func (a *Adapter) reconcileSelfSteal(ctx context.Context, inbounds []InboundConfig) {
	// Every inbound the core is about to serve, not one: each self-steal
	// inbound renders dest = selfStealAddr and needs its site there (A-129).
	sites := selfStealSites(inbounds)
	want := len(sites) > 0
	key := selfStealKey(sites)

	a.mu.Lock()
	cur := a.selfSteal
	a.mu.Unlock()

	// Already in the desired state: off-and-nil, or on with the same sites (a
	// changed name or upstream restarts the fallback with the new set).
	if !want && cur == nil {
		return
	}
	if want && cur != nil && cur.key == key {
		return
	}

	// Stop the existing server (mode turned off, or the sites changed).
	if cur != nil {
		if err := cur.stop(ctx); err != nil {
			a.logger.Warn("xray self-steal stop failed", "err", err)
		}
		a.mu.Lock()
		a.selfSteal = nil
		a.mu.Unlock()
	}
	if !want {
		return
	}

	srv, err := startSelfSteal(selfStealAddr, sites, a.logger)
	if err != nil {
		// Non-fatal: xray still starts, but REALITY's dest (127.0.0.1:8443)
		// won't answer until the next reconcile. Surface loudly.
		a.logger.Error("xray self-steal start failed; REALITY dest will not answer",
			"sites", key, "err", err)
		return
	}
	a.mu.Lock()
	a.selfSteal = srv
	a.mu.Unlock()
}

// sortedClients returns the user map in deterministic order so successive
// renders produce byte-identical config files (helpful for tests + diff'ing).
func sortedClients(users map[string]xrayClient) []xrayClient {
	out := make([]xrayClient, 0, len(users))
	for _, c := range users {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Email < out[j].Email })
	return out
}

// Installed reports whether the xray binary is on this machine. Empty path is
// config-only mode, which writes a config and spawns nothing.
func (a *Adapter) Installed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return core.BinaryPresent(a.cfg.BinaryPath)
}

// ReservedPorts: the loopback gRPC port xray opens for per-user counters.
//
// The default is mirrored from withDefaults rather than left at zero: the
// running core listens on 8080 whether or not anybody wrote it down, so a list
// that omitted it would leave the panel promising a port that is taken.
func (a *Adapter) ReservedPorts() []core.ReservedPort {
	a.mu.Lock()
	apiPort := a.cfg.Inbound.ApiPort
	a.mu.Unlock()
	if apiPort == 0 {
		apiPort = 8080
	}
	return []core.ReservedPort{{Owner: "xray-api", Port: apiPort}}
}

// SyncUserState reapplies the roster after a revision whose outcome was uncertain.
func (a *Adapter) SyncUserState(_ string) error {
	if !a.Provisioned() {
		return nil
	}
	return a.regenerateAndRestart(context.Background())
}
