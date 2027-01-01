// Package hysteria implements CoreAdapter for the Hysteria 2 proxy core.
//
// Architecture:
//   - The agent maintains an in-memory map of `password → userId`. AddUser /
//     RemoveUser mutate this map.
//   - Hysteria server runs as a subprocess (when BinaryPath is configured)
//     and is told to authenticate clients via HTTP callback. The callback
//     URL points at our local auth server (see auth.go).
//   - When a client tries to connect, Hysteria POSTs to /auth on our local
//     server with the supplied password; we look it up in the map.
//
// Adding/removing users does NOT restart Hysteria, the state map is updated
// live and the next auth callback uses the new state; a removed user's open
// sessions are kicked over the traffic stats API.
package hysteria

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os/exec"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
)

const Name = "hysteria"

// Config holds per-instance settings. Defaults applied in New if zero.
type Config struct {
	// AuthCallbackHost is where the local /auth HTTP server binds.
	// Default: "127.0.0.1" (loopback only, Hysteria subprocess on same host).
	AuthCallbackHost string

	// AuthCallbackPort for the /auth HTTP server. Default: 9000.
	AuthCallbackPort int

	// AuthCallbackPath is the URL path the callback server listens on. The
	// path doubles as a shared secret: any local process on the VPS can
	// reach 127.0.0.1:9000, so a fixed "/auth" lets a low-priv attacker
	// brute-force passwords by hitting it directly. We generate a random
	// 32-hex-char suffix at New() (e.g. "/auth/9f3a…") and embed the same
	// path in hysteria-server's auth.http.url; probes of the canonical
	// "/auth" return 404. Empty → "/auth" (tests / backwards-compat only).
	AuthCallbackPath string

	// BinaryPath to the `hysteria` executable. If empty, the adapter runs in
	// callback-only mode (no subprocess), useful for tests and for slice 11
	// before slice 13 wires real subprocess + config generation.
	BinaryPath string

	// ConfigPath is the YAML config file passed to `hysteria server -c`.
	// Used both when BinaryPath is set (subprocess mode) and when the server
	// runs as an external systemd unit (slice 24b2: ApplyInbound rewrites
	// this file and asks systemd to restart the unit).
	ConfigPath string

	// Hostname is the public FQDN that Hysteria's ACME (Let's Encrypt http-01)
	// uses for cert issuance. Required for ApplyInbound to render config.yaml.
	// Set at install time via env (HYSTERIA_HOSTNAME), the panel never pushes
	// this; it's identity for the node, not per-inbound config.
	Hostname string

	// ACMEEmail is the contact address Let's Encrypt uses for renewal warnings.
	ACMEEmail string

	// ListenPort is the public UDP port Hysteria listens on. Default: 443.
	ListenPort int

	// ServiceUnit is the systemd unit name to restart after rewriting
	// ConfigPath (slice 24b2). When empty, ApplyInbound writes the YAML but
	// skips the restart, useful for tests, dry-runs, and the case where the
	// adapter manages hysteria as its own subprocess.
	ServiceUnit string

	// RunCmd is the injectable command runner used to invoke `systemctl
	// restart <ServiceUnit>`. Defaults to running the real binary via os/exec.
	// Tests inject a fake to assert which commands fire without spawning anything.
	RunCmd RunCmdFunc

	// CmdOutput runs a command for its output (`systemctl show`, A-265).
	// Defaults to os/exec; tests inject a fake.
	CmdOutput CmdOutputFunc

	// RuntimeUnitDir is where the log level drop-in of ServiceUnit goes
	// (A-265). Default: RuntimeUnitDir, /run/systemd/system.
	RuntimeUnitDir string

	// ProcRoot is where a process's environment is read from, to tell the
	// level the unit's process actually runs with. Default: /proc.
	ProcRoot string

	// ACMEDir is hysteria's certmagic storage, where the ACME certificate it
	// obtained lives (acme_cert.go). Empty: found the way hysteria finds it.
	ACMEDir string

	// TrafficStatsListen is the `host:port` where hysteria-server's traffic
	// API listens (e.g. "127.0.0.1:9999"). When set, renderConfig emits a
	// `trafficStats:` block in /etc/hysteria/config.yaml and GetStats polls
	// the endpoint to populate per-user uplink/downlink bytes. Empty disables
	// stats collection (GetStats returns user list with zero counters).
	TrafficStatsListen string

	// TrafficStatsSecret is the bearer token the adapter sends as the
	// `Authorization:` header when polling the traffic API. Hysteria-server
	// requires it to match `trafficStats.secret` in its config. Generated
	// once at install time and persisted in /etc/iceslab-node/env.
	TrafficStatsSecret string

	// HTTPClient is the client used to poll the traffic API. Nil → built
	// at first use with a short timeout. Tests inject a recorder.
	HTTPClient HTTPClient
}

// HTTPClient is the subset of *http.Client we use, keeps the adapter
// testable without dragging the full Client surface into mocks.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// RunCmdFunc executes an external command synchronously. The default impl
// shells out via os/exec; tests pass a recorder fake.
type RunCmdFunc func(ctx context.Context, name string, args ...string) error

type Adapter struct {
	// See CoreVersion: asked again only when the binary on disk changes.
	versions core.VersionProbe

	cfg    Config
	logger *slog.Logger

	mu      sync.RWMutex
	users   map[string]userEntry // key: HysteriaPassword
	inbound InboundConfig        // last applied panel config; zero value = none

	// kickPending: removed users whose kick failed (RemoveUser), by user id.
	kickPending map[string]bool

	// The node-level hand-off to the chain, phase 6. nil = this node is not a
	// hysteria entry of a cascade, and the config carries no outbounds at all,
	// which is what every hysteria node rendered before the phase.
	chain *ChainHandoff

	callbackSrv *http.Server
	proc        *subprocess.Subprocess // hysteria subprocess; nil when BinaryPath is empty

	// Cached `systemctl is-active` probe for systemd mode (guarded by mu).
	// Healthy() serves unitHealthy and refreshes it in the background once
	// older than unitProbeTTL, so the health path never forks systemctl inline
	// (same shape as the AmneziaWG adapter's cached probe).
	unitCheckedAt time.Time
	unitHealthy   bool
	unitProbing   bool

	// idled: Idle stopped the unit and nothing has been applied since, so a
	// second push naming no hysteria does not stop it again.
	idled bool
	// The file may already contain a new drawing when systemd refuses
	// its restart. A matching push must still confirm that operation.
	restartPending string

	// tls: the certificate the last written config serves (E30a), reported in
	// the healthcheck. nil until a config is written.
	tls *core.TLSFact

	// unitACMEDir: HYSTERIA_ACME_DIR from the unit's environment, read with
	// the log level (log_dropin.go); "" when the unit sets none.
	unitACMEDir string
}

type userEntry struct {
	UserID   string
	Username string
}

// New builds an adapter with defaults filled in.
func New(cfg Config, logger *slog.Logger) *Adapter {
	if cfg.AuthCallbackHost == "" {
		cfg.AuthCallbackHost = "127.0.0.1"
	}
	if cfg.AuthCallbackPort == 0 {
		cfg.AuthCallbackPort = 9000
	}
	if cfg.AuthCallbackPath == "" {
		cfg.AuthCallbackPath = "/auth/" + randomHex(16)
	}
	if cfg.RunCmd == nil {
		cfg.RunCmd = defaultRunCmd
	}
	if cfg.CmdOutput == nil {
		cfg.CmdOutput = defaultCmdOutput
	}
	if cfg.RuntimeUnitDir == "" {
		cfg.RuntimeUnitDir = RuntimeUnitDir
	}
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	return &Adapter{
		cfg:    cfg,
		logger: logger,
		users:  make(map[string]userEntry),
	}
}

// randomHex returns n random bytes hex-encoded (2n chars). PANICs on RNG
// failure, the auth-callback URL is a shared secret, an enumerable
// time-derived fallback would defeat the whole defence (anyone with
// approximate boot timestamp could guess the path). An agent that can't
// read /dev/urandom should refuse to start; the panic propagates up
// through New() → Start() to the supervisor.
func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("hysteria adapter: crypto/rand failure (no system entropy?): %v", err))
	}
	return hex.EncodeToString(buf)
}

// validateTrafficStatsListen rejects non-loopback bind addresses. Hysteria's
// traffic API exposes per-user byte counters and accepts a single shared
// secret as bearer; binding it to 0.0.0.0 (e.g. for debugging) demotes the
// secret to the only barrier against any internet host enumerating users.
// We refuse to start in that configuration.
func validateTrafficStatsListen(listen string) error {
	if listen == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("invalid host:port %q: %w", listen, err)
	}
	if host == "" || host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("TrafficStatsListen host %q is not an IP, refuse to bind unresolved", host)
	}
	if !ip.IsLoopback() {
		return fmt.Errorf("TrafficStatsListen %q is not loopback, refuse to expose traffic API publicly", listen)
	}
	return nil
}

// defaultRunCmd shells out via os/exec. Production path; tests inject a fake.
func defaultRunCmd(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %w (output: %s)", name, args, err, string(out))
	}
	return nil
}

func (a *Adapter) Name() string { return Name }

// Engine reports the native proxy core. Hysteria2 runs on the hysteria binary;
// engine-choice can alternatively route hy2 to the sing-box adapter.
func (a *Adapter) Engine() string { return "hysteria" }

// Start brings up the auth-callback server, then optionally spawns the
// hysteria subprocess via the shared subprocess package.
//
// Two lifecycle modes:
//
//	ServiceUnit set    → hysteria runs as a systemd unit (install-iceslab-node.sh
//	                     wrote /etc/systemd/system/hysteria.service). The
//	                     agent only writes the config + reloads via
//	                     `systemctl restart <unit>` on ApplyInbound.
//	                     We MUST NOT also spawn an in-process copy or
//	                     the two compete for :443/udp and the second one
//	                     FATALs on "address already in use".
//
//	ServiceUnit empty  → "spawn mode", agent owns the subprocess. Used
//	                     in tests + setups that don't want systemd in
//	                     the lifecycle loop.
//
// LogLevelEnv (A-265): no line of hysteria's journal may say who connected
// from where. Read at app/v2.12.3:
//   - info, its default (app/cmd/root.go:120): "client connected" and "client
//     disconnected" with the client's address and the user's id
//     (app/cmd/server.go:1805, :1809);
//   - warn: "TCP error" and "UDP error" with the client's address, the user's
//     id and, for TCP, where to (app/cmd/server.go:1820, :1832), one line per
//     connection that ends badly (stand 26.10, aeza-de-01);
//   - error: nothing of a client. What the server writes there is its own
//     trouble (app/cmd/server.go:604 realm, :1529 reverse proxy, :1753
//     shutdown, :1798 database download), plus the Fatal lines it dies on.
//     A certificate that fails to come is there too: certmagic v0.25.4 (its
//     go.mod) logs "could not get certificate from issuer" (config.go:687),
//     "will retry" (async.go:131) and a failed renewal (maintain.go:73) at
//     error, and acmez v3.1.6 "challenge failed" (client.go:570).
//
// Its config has no log key: only HYSTERIA_LOG_LEVEL (app/cmd/root.go:24) or
// -l set it. The spawned process gets it here; the systemd unit from its
// installer (bootstrap-hysteria.sh) on new nodes, and from the agent's runtime
// drop-in where it carries another level or none (log_dropin.go).
const LogLevelEnv = "HYSTERIA_LOG_LEVEL=error"

func (a *Adapter) Start(ctx context.Context) error {
	if err := validateTrafficStatsListen(a.cfg.TrafficStatsListen); err != nil {
		return fmt.Errorf("invalid TrafficStatsListen: %w", err)
	}
	if err := a.startAuthCallback(); err != nil {
		return fmt.Errorf("start auth callback: %w", err)
	}

	if a.cfg.BinaryPath == "" {
		a.logger.Info("hysteria binary not configured, callback-only mode")
		return nil
	}

	if a.cfg.ServiceUnit != "" {
		a.logger.Info("hysteria managed by systemd, skipping in-process spawn",
			"unit", a.cfg.ServiceUnit,
		)
		a.ensureUnitLogLevel(ctx)
		return nil
	}

	proc := subprocess.New(subprocess.Config{
		Name:           Name,
		Binary:         a.cfg.BinaryPath,
		Args:           []string{"server", "-c", a.cfg.ConfigPath},
		Env:            []string{LogLevelEnv},
		Logger:         a.logger,
		MaxRestarts:    subprocess.DefaultMaxRestarts,
		RestartBackoff: subprocess.DefaultRestartBackoff,
	})
	if err := proc.Start(ctx); err != nil {
		// Best-effort: tear down the auth callback we just started.
		_ = a.stopAuthCallback(context.Background())
		return err
	}
	a.mu.Lock()
	a.proc = proc
	a.mu.Unlock()
	return nil
}

// Idle implements core.Idler: no hysteria inbound in the last push.
//
// Only where systemd runs hysteria (ServiceUnit set, what every bootstrap
// writes now): the unit is stopped, not killed, and the applied inbound is
// forgotten, so the same inbound pushed again rewrites the config and
// `systemctl restart`s the unit back up. The auth callback stays: the agent
// holds it, not hysteria. Spawn mode has no managed restart on a push.
// Refuse a stop receipt for an owned subprocess until an explicit Stop.
func (a *Adapter) Idle(ctx context.Context) error {
	if a.cfg.ServiceUnit == "" {
		a.mu.RLock()
		spawned := a.proc != nil
		a.mu.RUnlock()
		if spawned {
			return fmt.Errorf("hysteria idle: spawned process requires an explicit stop")
		}
		return nil
	}
	// A callback-only installation can still own a separate systemd unit.
	// Serialize with restartLocked. Only a successful stop can be reused by
	// the next empty push, including when the agent started with no inbound.
	a.mu.Lock()
	defer a.mu.Unlock()
	before, err := unitConfig(a.cfg.ConfigPath)
	if err != nil {
		return err
	}
	if a.inbound == (InboundConfig{}) && a.idled && before == nil {
		return nil
	}
	a.inbound = InboundConfig{}
	a.idled = false
	a.restartPending = ""
	a.unitCheckedAt = time.Time{}
	if err := a.cfg.RunCmd(ctx, "systemctl", "stop", a.cfg.ServiceUnit); err != nil {
		return fmt.Errorf("hysteria idle: stop %s: %w", a.cfg.ServiceUnit, err)
	}
	if err := retireUnitConfig(a.cfg.ConfigPath, before); err != nil {
		return err
	}
	a.idled = true
	a.logger.Info("hysteria: no inbound in the last push, unit stopped", "unit", a.cfg.ServiceUnit)
	return nil
}

// Stop gracefully shuts down the subprocess (if any) and then the callback
// server, with a 5s deadline before SIGKILL.
func (a *Adapter) Stop(ctx context.Context) error {
	a.mu.Lock()
	proc := a.proc
	a.proc = nil
	a.mu.Unlock()

	var firstErr error
	if proc != nil {
		if err := proc.Stop(ctx); err != nil {
			firstErr = err
		}
	}
	if err := a.stopAuthCallback(ctx); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (a *Adapter) AddUser(user core.User) error {
	if user.HysteriaPassword == "" {
		// User has no Hysteria credentials, nothing to do for this protocol.
		return nil
	}
	// The map is keyed by password, so a reissued password was added beside
	// the old one and the old one kept authenticating (22.10). The user's other
	// passwords go, and the sessions opened with them are kicked, as on a
	// removal; a kick still owed from a failed removal or rotation goes too.
	a.mu.Lock()
	held := a.kickPending[user.UserID]
	for password, entry := range a.users {
		if entry.UserID == user.UserID && password != user.HysteriaPassword {
			delete(a.users, password)
			held = true
		}
	}
	a.users[user.HysteriaPassword] = userEntry{
		UserID:   user.UserID,
		Username: user.Username,
	}
	a.mu.Unlock()
	if !held {
		return nil
	}
	if err := a.kick(user.UserID); err != nil {
		return fmt.Errorf("hysteria: kick the sessions of the user's old password: %w", err)
	}
	return nil
}

// RemoveUser forgets the user's password, so the auth callback refuses the
// next connection, and kicks the sessions already open (A-120, 22.10).
// hysteria asks the callback only when a client connects, and a QUIC session
// of a router that never reconnects lived on for hours: a disabled, expired or
// over-limit user kept going and kept counting. The kick goes through the
// traffic stats API (POST /kick), after the password is gone, so the client's
// reconnect is refused. A kick that fails fails the call and is remembered,
// so the panel's retry kicks again although the password is already gone.
func (a *Adapter) RemoveUser(userID string) error {
	a.mu.Lock()
	held := a.kickPending[userID]
	for password, entry := range a.users {
		if entry.UserID == userID {
			delete(a.users, password)
			held = true
		}
	}
	a.mu.Unlock()
	if !held {
		return nil
	}
	if err := a.kick(userID); err != nil {
		return fmt.Errorf("hysteria: kick the removed user's open sessions: %w", err)
	}
	return nil
}

// kick closes the user's open sessions when the traffic stats API is there
// and hysteria serves; a failure is remembered in kickPending for the next
// AddUser/RemoveUser of the user, a success clears it. Called without mu.
func (a *Adapter) kick(userID string) error {
	a.mu.RLock()
	listen, secret, client := a.cfg.TrafficStatsListen, a.cfg.TrafficStatsSecret, a.cfg.HTTPClient
	a.mu.RUnlock()
	if listen == "" || secret == "" || !a.serving() {
		return nil
	}
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	err := kickUsers(client, listen, secret, []string{userID})
	a.mu.Lock()
	if err != nil {
		if a.kickPending == nil {
			a.kickPending = make(map[string]bool)
		}
		a.kickPending[userID] = true
	} else {
		delete(a.kickPending, userID)
	}
	a.mu.Unlock()
	return err
}

// kickUsers closes the open sessions of these users (hysteria's traffic stats
// API, POST /kick with a JSON list of the ids the auth callback returned).
func kickUsers(client HTTPClient, listen, secret string, ids []string) error {
	body, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/kick", listen), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("traffic API /kick HTTP %d", resp.StatusCode)
	}
	return nil
}

// GetStats returns per-user uplink/downlink byte counters.
//
// Implementation pulls from hysteria-server's traffic API endpoint
// (`trafficStats:` block in config.yaml, see renderConfig). The endpoint
// returns a JSON map keyed by the userId we returned from /auth callback:
//
//	{
//	  "user-uuid-1": {"tx": 12345, "rx": 67890},
//	  "user-uuid-2": {"tx": 100,   "rx": 200}
//	}
//
// We hit it with ?clear=1 so hysteria resets counters after read, that
// way the panel can ingest deltas instead of computing them itself, same
// model as xray's `statsquery -reset`.
//
// Soft-fails on every error path (network, auth, parse): returns the
// known userId list with zero counters so a temporary stats outage
// doesn't poison the cron poller for the rest of the node's adapters.
func (a *Adapter) GetStats() (*core.Stats, error) {
	a.mu.RLock()
	statsListen := a.cfg.TrafficStatsListen
	statsSecret := a.cfg.TrafficStatsSecret
	httpClient := a.cfg.HTTPClient
	users := make([]userEntry, 0, len(a.users))
	for _, e := range a.users {
		users = append(users, e)
	}
	a.mu.RUnlock()

	out := make([]core.UserStats, 0, len(users))

	// Stats endpoint not configured (older agent OR explicitly disabled),
	// return the userId list with zero counters so the panel still sees
	// who's registered even without traffic data. And a hysteria that is not
	// serving is not asked (E36): every adapter is registered on every node, so
	// an idle one was asked anyway, answered with a refused connection, and put
	// a WARN in the journal every 30 s. Nothing is lost by the zeros: hysteria
	// counts until it is read, and a stopped one has nothing to count.
	if statsListen == "" || statsSecret == "" || !a.serving() {
		for _, e := range users {
			out = append(out, core.UserStats{UserID: e.UserID})
		}
		return &core.Stats{Users: out}, nil
	}

	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}

	counters, err := fetchTrafficStats(httpClient, statsListen, statsSecret)
	if err != nil {
		// NoData, not zeros (A-163): absent, the panel moves nothing.
		a.logger.Warn("hysteria GetStats: traffic API fetch failed", "err", err)
		return &core.Stats{NoData: true}, nil
	}

	for _, e := range users {
		c := counters[e.UserID]
		out = append(out, core.UserStats{
			UserID:   e.UserID,
			BytesIn:  c.Tx,
			BytesOut: c.Rx,
		})
	}
	return &core.Stats{Users: out}, nil
}

// serving: hysteria is up for this adapter to ask. Nothing applied (a fresh
// node, or Idle forgot the inbound) is not serving whatever systemd says; past
// that, the same verdict Healthy gives: the unit where systemd runs it, the
// process in spawn mode. A hysteria this agent does not run (no BinaryPath) is
// someone else's and is asked, as before.
func (a *Adapter) serving() bool {
	if a.cfg.BinaryPath == "" {
		return true
	}
	a.mu.RLock()
	applied := a.inbound != (InboundConfig{})
	proc := a.proc
	a.mu.RUnlock()
	if !applied {
		return false
	}
	if a.cfg.ServiceUnit != "" {
		return a.unitActive()
	}
	return proc != nil && proc.Running()
}

// trafficStat mirrors the per-user shape of hysteria's traffic API
// response. Field names are byte counters since the last reset
// (we always pass ?clear=1).
type trafficStat struct {
	Tx int64 `json:"tx"`
	Rx int64 `json:"rx"`
}

func fetchTrafficStats(client HTTPClient, listen, secret string) (map[string]trafficStat, error) {
	url := fmt.Sprintf("http://%s/traffic?clear=1", listen)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", secret)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("traffic API HTTP %d", resp.StatusCode)
	}
	var out map[string]trafficStat
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}

// unitProbeTTL caps how often Healthy() shells out to `systemctl is-active`.
const unitProbeTTL = 20 * time.Second

// Healthy reports whether the adapter is ready to serve traffic.
// In callback-only mode (no BinaryPath), only the auth-callback server
// must be up. With a binary configured, hysteria itself must also be up, and
// how we establish that depends on who owns its lifecycle:
//
//	ServiceUnit set    → systemd owns it. Start() deliberately skips the
//	                     in-process spawn, so a.proc is nil BY DESIGN and
//	                     asserting it reports every systemd-managed node as
//	                     permanently unhealthy, which is how genuine
//	                     degradation went unnoticed in the field. Ask systemd.
//	ServiceUnit empty  → spawn mode, we own the subprocess and can check it
//	                     directly.
func (a *Adapter) Healthy() bool {
	a.mu.RLock()
	callbackUp := a.callbackSrv != nil
	proc := a.proc
	a.mu.RUnlock()

	if !callbackUp {
		return false
	}
	if a.cfg.BinaryPath == "" {
		return true
	}
	if a.cfg.ServiceUnit != "" {
		return a.unitActive()
	}
	return proc != nil && proc.Running()
}

// unitActive reports the cached verdict on the systemd unit, refreshing it in
// the background when stale. Serving a slightly old answer is the point: the
// panel's healthcheck fan-out hits every node, and forking systemctl inline on
// each call would put an external process on that hot path.
func (a *Adapter) unitActive() bool {
	a.mu.Lock()
	if a.unitCheckedAt.IsZero() {
		// Nothing cached yet, so probe synchronously rather than report a
		// zero-value verdict we never actually measured.
		a.mu.Unlock()
		return a.probeUnit()
	}
	if time.Since(a.unitCheckedAt) >= unitProbeTTL && !a.unitProbing {
		a.unitProbing = true
		go func() {
			a.probeUnit()
			a.mu.Lock()
			a.unitProbing = false
			a.mu.Unlock()
		}()
	}
	res := a.unitHealthy
	a.mu.Unlock()
	return res
}

// probeUnit asks systemd whether the hysteria unit is active and caches the
// answer. `systemctl is-active` exits non-zero for every state but active, so
// the error IS the signal. Bounded by 2s so a wedged systemctl cannot pin the
// background refresh forever.
func (a *Adapter) probeUnit() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := a.cfg.RunCmd(ctx, "systemctl", "is-active", "--quiet", a.cfg.ServiceUnit)
	ok := err == nil
	a.mu.Lock()
	a.unitHealthy = ok
	a.unitCheckedAt = time.Now()
	a.mu.Unlock()
	return ok
}

// ApplyInbound parses panel-pushed Hysteria config, diffs vs the last applied
// state, and on change rewrites ConfigPath + restarts the systemd unit.
//
// Idempotent: byte-equivalent input → no-op (no file rewrite, no systemctl).
//
// Hysteria's runtime config lives under a separate systemd unit (typically
// `hysteria-server.service`), not under node-agent. node-agent has the
// privileges to rewrite the YAML and trigger `systemctl restart`, that's
// what RunCmd does. The cross-unit dependency is intentional: the upstream
// hysteria binary self-manages ACME, and we don't want to fight it.
//
// When ConfigPath is empty, the adapter logs and returns nil without writing,
// useful for callback-only nodes (config managed by hand).
func (a *Adapter) ApplyInbound(port int, rawCfg json.RawMessage) error {
	var wire inboundCfgWire
	if err := json.Unmarshal(rawCfg, &wire); err != nil {
		return fmt.Errorf("hysteria ApplyInbound: parse cfg: %w", err)
	}
	newInbound := wire.toInboundConfig(port)

	a.mu.Lock()
	defer a.mu.Unlock()

	if inboundEqual(a.inbound, newInbound) && a.restartPending == "" {
		a.logger.Info("hysteria ApplyInbound: config unchanged, skipping rewrite")
		return nil
	}

	if a.cfg.ConfigPath == "" {
		a.logger.Info("hysteria ApplyInbound: ConfigPath not set, accepting in memory only",
			"obfs", newInbound.ObfsPassword != "",
			"masquerade", newInbound.MasqueradeURL != "")
		a.inbound = newInbound
		return nil
	}

	if err := a.rewriteLocked(newInbound, a.chain, "ApplyInbound"); err != nil {
		return err
	}
	a.inbound = newInbound
	a.idled = false
	a.logger.Info("hysteria ApplyInbound: config rewritten",
		"path", a.cfg.ConfigPath,
		"obfs", newInbound.ObfsPassword != "",
		"masquerade", newInbound.MasqueradeURL != "",
		"bandwidth", newInbound.BrutalUpMbps > 0 || newInbound.BrutalDownMbps > 0,
		"chain", a.chain != nil)
	return a.restartLocked("ApplyInbound")
}

var _ core.ACMEUser = (*Adapter)(nil)

// UsesACME implements core.ACMEUser (A-280): the config written for the
// applied inbound takes its certificate over ACME, the `acme:` branch of
// renderConfig (inbound.go:220, :229-236, :274-283): an inbound with no panel
// pair. The self-signed pair (E30a) and nothing applied (or idled, which
// clears the inbound) need no 80/tcp. Nothing is written without ConfigPath,
// so nothing of ours runs then either.
func (a *Adapter) UsesACME() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.ConfigPath != "" && a.inbound != (InboundConfig{}) && a.inbound.TLSCertPEM == ""
}

// ApplyCascade implements core.CascadeReceiver: the node-level hand-off to the
// chain, phase 6.
//
// nil means this push did not make this node a hysteria entry: either no
// cascade at all, or a cascade whose entry is another core. Unlike the xray
// adapter there is no transitional copy on the inbound to fall back to, so nil
// simply means "no outbounds", which is the config every hysteria node had
// before the phase.
//
// A hand-off that changed re-renders at once, with the inbound this adapter
// already holds. If no inbound has arrived yet it is only remembered: this is
// called BEFORE the inbounds of the same push are dispatched, and the render
// that follows in ApplyInbound picks it up. One consequence worth knowing: a
// push that changes both the inbound and the hand-off restarts the core twice.
//
// Compared by value, like everything else here: a push that repeats the same
// hand-off must be a no-op, or every applyInbounds would restart the core and
// drop every live connection on the node.
func (a *Adapter) ApplyCascade(raw json.RawMessage) error {
	var handoff *ChainHandoff
	if len(raw) > 0 && string(raw) != "null" {
		var wire chainHandoffWire
		if err := json.Unmarshal(raw, &wire); err != nil {
			return fmt.Errorf("hysteria ApplyCascade: %w", err)
		}
		handoff = &ChainHandoff{Port: wire.Port, Username: wire.Username, Password: wire.Password}
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if handoffEqual(a.chain, handoff) && a.restartPending != "ApplyCascade" {
		return nil
	}
	// No inbound yet, or nothing to write to: remember it for the render that
	// comes. Nothing is on disk to fix, so nothing is restarted.
	if a.inbound == (InboundConfig{}) || a.cfg.ConfigPath == "" {
		a.chain = handoff
		return nil
	}
	// Rendered BEFORE it is stored: a hand-off the renderer refuses must not
	// become the state the next ApplyInbound silently renders against.
	if err := a.rewriteLocked(a.inbound, handoff, "ApplyCascade"); err != nil {
		return err
	}
	a.chain = handoff
	a.logger.Info("hysteria ApplyCascade: hand-off to the chain changed",
		"chain", handoff != nil, "path", a.cfg.ConfigPath)
	return a.restartLocked("ApplyCascade")
}

// rewriteLocked renders and writes the config. Caller holds mu.
func (a *Adapter) rewriteLocked(inbound InboundConfig, handoff *ChainHandoff, who string) error {
	blob, err := renderConfig(a.cfg, inbound, handoff)
	if err != nil {
		return fmt.Errorf("hysteria %s: render: %w", who, err)
	}
	// The panel's pair goes on disk BEFORE the config that points at it, and is
	// checked first: a pair that does not match fails the push in words.
	fact := &core.TLSFact{Source: "acme"}
	if inbound.TLSCertPEM != "" {
		cert, err := parseTLSPair(inbound.TLSCertPEM, inbound.TLSKeyPEM)
		if err != nil {
			return fmt.Errorf("hysteria %s: %w", who, err)
		}
		if err := writeTLSPair(a.cfg.ConfigPath, inbound.TLSCertPEM, inbound.TLSKeyPEM); err != nil {
			return fmt.Errorf("hysteria %s: write tls pair: %w", who, err)
		}
		fact = &core.TLSFact{Source: "self-signed", CertSha256: certFingerprint(cert), NotAfter: cert.NotAfter}
	}
	if a.cfg.ServiceUnit != "" {
		blob = append([]byte(managedYAML), blob...)
	}
	if err := writeConfig(a.cfg.ConfigPath, blob); err != nil {
		return fmt.Errorf("hysteria %s: write %s: %w", who, a.cfg.ConfigPath, err)
	}
	a.tls = fact
	return nil
}

// TLSFact implements core.TLSReporter: the certificate the last written config
// serves. nil until one is written. For ACME, the notAfter of the certificate
// hysteria holds in its storage (acme_cert.go); zero, "unknown", while there
// is none there yet.
func (a *Adapter) TLSFact() *core.TLSFact {
	a.mu.RLock()
	if a.tls == nil {
		a.mu.RUnlock()
		return nil
	}
	f := *a.tls
	host := a.inbound.Hostname
	if host == "" {
		host = a.cfg.Hostname
	}
	a.mu.RUnlock()
	if f.Source == "acme" && host != "" {
		if notAfter, ok := acmeNotAfter(a.acmeDir(), host); ok {
			f.NotAfter = notAfter
		}
	}
	return &f
}

// restartLocked asks systemd to pick up the rewritten config. Caller holds mu.
func (a *Adapter) restartLocked(who string) error {
	if a.cfg.ServiceUnit == "" {
		a.logger.Info("hysteria "+who+": ServiceUnit not set, skipping restart",
			"hint", "set HYSTERIA_SERVICE_UNIT to enable auto-restart")
		return nil
	}
	// Background context: the inbound HTTP request that triggered this call
	// may have a short deadline, but we want hysteria to come back up even
	// if the caller times out (matches the xray adapter's pattern).
	// A failed activation must not turn into a successful activation
	// after a reboot just because the unit still finds the candidate.
	a.restartPending = who
	before, err := unitConfig(a.cfg.ConfigPath)
	if err != nil {
		return err
	}
	if before == nil {
		return fmt.Errorf("hysteria %s: missing rendered config", who)
	}
	if err := a.cfg.RunCmd(context.Background(), "systemctl", "restart", a.cfg.ServiceUnit); err != nil {
		refusal := fmt.Errorf("hysteria %s: restart %s: %w", who, a.cfg.ServiceUnit, err)
		if cleanupErr := retireUnitConfig(a.cfg.ConfigPath, before); cleanupErr != nil {
			return fmt.Errorf("%w, retire failed candidate: %w", refusal, cleanupErr)
		}
		return refusal
	}
	a.restartPending = ""
	a.logger.Info("hysteria "+who+": service restarted", "unit", a.cfg.ServiceUnit)
	return nil
}

// LookupByPassword consults the in-memory state for a given password.
// Used by the local /auth callback handler.
func (a *Adapter) LookupByPassword(password string) (userID string, ok bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	entry, found := a.users[password]
	if !found {
		return "", false
	}
	return entry.UserID, true
}

// Installed reports whether the hysteria binary is on this machine. An empty
// path is callback-only mode: the auth server runs, the core does not, and
// calling that installed would tell the panel a core is here to serve people.
func (a *Adapter) Installed() bool { return core.BinaryPresent(a.cfg.BinaryPath) }

// ReservedPorts: the auth callback and the traffic-stats API.
//
// Neither is an inbound the panel knows about, and both are ordinary listening
// sockets. A profile saved onto one of them bound cleanly in the panel and then
// failed to listen on the node, in the journal, hours later.
//
// The stats API only when the binary is here: hysteria opens it, not the agent,
// so on a node without hysteria nothing listens there, and claiming the port
// would refuse an operator's profile on 9999 for a socket that does not exist.
// The auth callback stays either way: the agent itself holds it, even in
// callback-only mode.
func (a *Adapter) ReservedPorts() []core.ReservedPort {
	out := make([]core.ReservedPort, 0, 2)
	if a.cfg.AuthCallbackPort > 0 {
		out = append(out, core.ReservedPort{Owner: "hysteria-auth", Port: a.cfg.AuthCallbackPort})
	}
	if !a.Installed() {
		return out
	}
	if p := core.PortOfListenAddr(a.cfg.TrafficStatsListen); p > 0 {
		out = append(out, core.ReservedPort{Owner: "hysteria-stats", Port: p})
	}
	return out
}

// CoreVersion implements core.Versioner from `hysteria version` (its `Version:` line), re-asked only when
// the binary on disk changes, so an upgrade shows without an agent restart.
// Empty when the binary is absent or does not answer.
func (a *Adapter) CoreVersion() string {
	return a.versions.Version(a.cfg.BinaryPath, []string{"version"}, nil)
}

// SyncUserState reapplies the roster after a revision whose outcome was uncertain.
func (a *Adapter) SyncUserState(userID string) error {
	return a.kick(userID)
}
