package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
)

var (
	ErrGREInvalid     = errors.New("invalid GRE configuration")
	ErrGREUnsupported = errors.New("GRE unavailable")
	ErrGREConflict    = errors.New("GRE resource conflict")
	ErrGREStale       = errors.New("stale GRE revision")
	ErrGREUnverified  = errors.New("GRE reachability unverified")
)

const greOverhead = 24 // IPv4 plus unkeyed GRE, without checksum or sequence.

// GRESpec describes one end of an IPv4 GRE link entirely inside the agent.
type GRESpec struct {
	LinkID                uuid.UUID
	OuterLocal, OuterPeer netip.Addr
	InnerLocal, InnerPeer netip.Addr
	MTU                   int
}

// GREPath is prepared in a private table. Consumers must enforce interface
// binding and a fail-closed lookup before they may send user traffic through it.
type GREPath struct {
	Interface string
	Table     int
	Local     netip.Addr
	Peer      netip.Addr
	MTU       int
}

// GREConfig is local agent configuration. Each slot must have one manager and
// one state file in the agent's private directory across all agent restarts.
type GREConfig struct {
	Slot      int
	StatePath string
	IPBin     string
	PingBin   string
	Run       RunCmdFunc
	CanAdmin  func() error
}

type GREManager struct {
	cfg GREConfig
	mu  sync.Mutex
}

type greState struct {
	Slot         int
	Owner        uuid.UUID
	LinkID       uuid.UUID
	Revision     uint64
	Desired      *GRESpec // nil is a durable withdrawal tombstone.
	Policy       *greEndpoints
	Removed      bool   `json:",omitempty"` // Kernel cleanup was confirmed.
	RenewalFloor uint64 `json:",omitempty"`
}

func NewGREManager(cfg GREConfig) (*GREManager, error) {
	if cfg.Slot < 1 || cfg.Slot > 4095 || !filepath.IsAbs(cfg.StatePath) {
		return nil, fmt.Errorf("%w: slot or state path", ErrGREInvalid)
	}
	if cfg.IPBin == "" {
		cfg.IPBin = "ip"
	}
	if cfg.PingBin == "" {
		cfg.PingBin = "ping"
	}
	if cfg.Run == nil {
		cfg.Run = defaultRun
	}
	if cfg.CanAdmin == nil {
		cfg.CanAdmin = greNetAdmin
	}
	return &GREManager{cfg: cfg}, nil
}

func greNetAdmin() error {
	body, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(body), "\n") {
		if value, ok := strings.CutPrefix(line, "CapEff:"); ok {
			bits, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
			if err == nil && bits&(1<<12) != 0 {
				return nil
			}
			break
		}
	}
	return errors.New("CAP_NET_ADMIN required")
}

func validateGRE(s GRESpec) error {
	addrs := []netip.Addr{s.OuterLocal, s.OuterPeer, s.InnerLocal, s.InnerPeer}
	for i, addr := range addrs {
		if !addr.Is4() || !addr.IsGlobalUnicast() || addr.As4()[0] == 0 || addr.As4()[0] >= 240 ||
			(i >= 2 && !addr.IsPrivate()) || slices.Contains(addrs[:i], addr) {
			return fmt.Errorf("%w: need distinct IPv4 unicast endpoints and private inner endpoints", ErrGREInvalid)
		}
	}
	if s.LinkID == uuid.Nil || s.MTU < 1280 || s.MTU > 1476 {
		return fmt.Errorf("%w: link ID or MTU outside IPv4 GRE bounds", ErrGREInvalid)
	}
	return nil
}

func (m *GREManager) lock() (func(), error) {
	m.mu.Lock()
	// The stable sidecar is never renamed with the intent. A second process
	// must not adopt the same slot while the first is performing kernel IO.
	fd, err := syscall.Open(m.cfg.StatePath+".lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("open GRE state lock: %w", err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = syscall.Close(fd)
		m.mu.Unlock()
		return nil, fmt.Errorf("hold GRE state lock: %w", err)
	}
	return func() {
		_ = syscall.Close(fd)
		m.mu.Unlock()
	}, nil
}

func (m *GREManager) load() (greState, error) {
	var state greState
	body, err := os.ReadFile(m.cfg.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("read GRE intent: %w", err)
	}
	if err := json.Unmarshal(body, &state); err != nil || state.Slot != m.cfg.Slot ||
		state.Owner == uuid.Nil || state.LinkID == uuid.Nil || state.Revision == 0 ||
		(state.Removed && state.Desired != nil) ||
		state.Desired != nil && (validateGRE(*state.Desired) != nil || state.Desired.LinkID != state.LinkID ||
			state.Policy != nil && *state.Policy != (greEndpoints{state.Desired.InnerLocal, state.Desired.InnerPeer})) ||
		state.Policy != nil && (!state.Policy.Local.Is4() || !state.Policy.Peer.Is4() || !state.Policy.Local.IsPrivate() || !state.Policy.Peer.IsPrivate() || state.Policy.Local == state.Policy.Peer) {
		return greState{}, fmt.Errorf("%w: invalid persisted GRE intent", ErrGREConflict)
	}
	return state, nil
}

func (m *GREManager) save(state greState) error {
	body, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode GRE intent: %w", err)
	}
	if err := atomicfile.Write(m.cfg.StatePath, body, 0o600); err != nil {
		return fmt.Errorf("persist GRE intent: %w", err)
	}
	return nil
}

func (m *GREManager) name() string { return "gre-l" + strconv.Itoa(m.cfg.Slot) }
func (m *GREManager) table() int   { return 100000 + m.cfg.Slot }
func greAlias(owner uuid.UUID) string {
	return "iceslab:gre:" + owner.String()
}

func (m *GREManager) run(ctx context.Context, args ...string) ([]byte, error) {
	out, err := m.cfg.Run(ctx, m.cfg.IPBin, args...)
	if err != nil {
		// ip can include addresses, routing details and interface aliases in
		// stderr. Report only recognized, non-identifying failure causes.
		body := strings.ToLower(string(out))
		for _, cause := range []string{"network is down", "nexthop device is not up", "fib table does not exist", "invalid argument",
			"operation not permitted", "permission denied", "file exists", "cannot find device", "no such device", "no such process"} {
			if strings.Contains(body, cause) {
				return nil, fmt.Errorf("ip %s: %s: %w", strings.Join(args[:2], " "), cause, err)
			}
		}
		return nil, fmt.Errorf("ip %s: %w", strings.Join(args[:2], " "), err)
	}
	return out, nil
}

func (m *GREManager) inspect(ctx context.Context, out any, args ...string) error {
	body, err := m.run(ctx, args...)
	if err != nil {
		return err
	}
	if len(body) == 0 || body[0] != '[' {
		return errors.New("expected a JSON array from ip")
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode ip state: %w", err)
	}
	return nil
}

type greLink struct {
	Index int      `json:"ifindex"`
	Name  string   `json:"ifname"`
	Alias string   `json:"ifalias"`
	MTU   int      `json:"mtu"`
	Flags []string `json:"flags"`
	Info  struct {
		Kind string `json:"info_kind"`
		Data struct {
			Local string `json:"local"`
			Peer  string `json:"remote"`
			Link  string `json:"link"`
		} `json:"info_data"`
	} `json:"linkinfo"`
}

type greAddressEntry struct {
	Local string `json:"local"`
	Bits  int    `json:"prefixlen"`
}

type greAddress struct {
	Name  string            `json:"ifname"`
	Addrs []greAddressEntry `json:"addr_info"`
}

type greRoute struct {
	Dst     string          `json:"dst"`
	Dev     string          `json:"dev"`
	Table   json.RawMessage `json:"table"`
	Type    string          `json:"type"`
	Scope   string          `json:"scope"`
	Src     string          `json:"prefsrc"`
	Proto   string          `json:"protocol"`
	MTU     int             `json:"mtu"`
	Metrics json.RawMessage `json:"metrics"`
}

func (r greRoute) tableIs(table string) bool {
	return strings.Trim(string(r.Table), "\"") == table
}

func (r greRoute) pathMTU(linkMTU int) (int, error) {
	if r.MTU > 0 {
		linkMTU = min(linkMTU, r.MTU)
	}
	type metric struct {
		MTU int `json:"mtu"`
	}
	if len(r.Metrics) != 0 {
		var metrics []metric
		if r.Metrics[0] == '{' {
			metrics = make([]metric, 1)
			if err := json.Unmarshal(r.Metrics, &metrics[0]); err != nil {
				return 0, fmt.Errorf("decode underlay route metric: %w", err)
			}
		} else if err := json.Unmarshal(r.Metrics, &metrics); err != nil {
			return 0, fmt.Errorf("decode underlay route metrics: %w", err)
		}
		for _, value := range metrics {
			if value.MTU > 0 {
				linkMTU = min(linkMTU, value.MTU)
			}
		}
	}
	return linkMTU, nil
}

type greInventory struct {
	links  []greLink
	addrs  []greAddress
	routes []greRoute
	rules  []grePolicyRule
}

func (m *GREManager) inventory(ctx context.Context) (greInventory, error) {
	var v greInventory
	if err := m.inspect(ctx, &v.links, "-j", "-d", "link", "show"); err != nil {
		return v, err
	}
	if err := m.inspect(ctx, &v.addrs, "-j", "-4", "address", "show"); err != nil {
		return v, err
	}
	if err := m.inspect(ctx, &v.routes, "-j", "-N", "-4", "route", "show", "table", "all"); err != nil {
		return v, err
	}
	if err := m.inspect(ctx, &v.rules, "-j", "-N", "-4", "rule", "show"); err != nil {
		return v, err
	}
	return v, nil
}

func greHost(dst string) (netip.Addr, bool) {
	if addr, err := netip.ParseAddr(dst); err == nil && addr.Is4() {
		return addr, true
	}
	prefix, err := netip.ParsePrefix(dst)
	return prefix.Addr(), err == nil && prefix.Addr().Is4() && prefix.Bits() == 32
}

func (m *GREManager) owned(v greInventory, state greState) (greLink, error) {
	if _, err := m.policies(v, state.Policy); err != nil {
		return greLink{}, err
	}
	var found greLink
	for _, link := range v.links {
		if link.Name == m.name() {
			var reason string
			switch {
			case found.Name != "":
				reason = "duplicate name"
			case state.Owner == uuid.Nil:
				reason = "no persisted owner"
			case link.Info.Kind != "gre":
				reason = "wrong link kind"
			case link.Alias == "":
				reason = "missing ifalias"
			case link.Alias != greAlias(state.Owner):
				reason = "ownership tag mismatch"
			}
			if reason != "" {
				return greLink{}, fmt.Errorf("%w: occupied GRE interface (%s)", ErrGREConflict, reason)
			}
			found = link
		}
	}
	table := strconv.Itoa(m.table())
	count := 0
	for _, route := range v.routes {
		if route.tableIs(table) {
			addr, host := greHost(route.Dst)
			count++
			// The dedicated table may contain only the owned link's single peer route.
			if found.Name == "" || route.Dev != found.Name || (route.Scope != "link" && route.Scope != "253") ||
				(route.Proto != "static" && route.Proto != "4") || !host || !addr.IsPrivate() || count != 1 {
				return greLink{}, fmt.Errorf("%w: occupied GRE routing table", ErrGREConflict)
			}
		} else if found.Name != "" && route.Dev == found.Name &&
			!((route.Type == "local" || route.Type == "2") && (route.tableIs("local") || route.tableIs("255"))) {
			return greLink{}, fmt.Errorf("%w: GRE interface used outside its routing table", ErrGREConflict)
		}
	}
	return found, nil
}

// Verify the result of our exclusive, successful link add before addressing
// or raising it. Some kernel/iproute2 combinations only set IFLA_IFALIAS on
// link set. Never stamp a link after a failed/ambiguous create or on replay.
func (m *GREManager) confirmCreatedOwner(ctx context.Context, state greState, spec GRESpec) error {
	inspect := func() (greLink, error) {
		var links []greLink
		if err := m.inspect(ctx, &links, "-j", "-d", "link", "show", "dev", m.name()); err != nil {
			return greLink{}, err
		}
		if len(links) != 1 || links[0].Name != m.name() || links[0].Index <= 0 || links[0].Info.Kind != "gre" ||
			links[0].Info.Data.Local != spec.OuterLocal.String() || links[0].Info.Data.Peer != spec.OuterPeer.String() ||
			slices.Contains(links[0].Flags, "UP") {
			return greLink{}, fmt.Errorf("%w: created GRE interface identity changed", ErrGREConflict)
		}
		return links[0], nil
	}
	link, err := inspect()
	if err != nil {
		return err
	}
	alias := greAlias(state.Owner)
	if link.Alias == alias {
		return nil
	}
	if link.Alias != "" {
		return fmt.Errorf("%w: created GRE interface has another ownership tag", ErrGREConflict)
	}
	if _, err := m.run(ctx, "link", "set", "dev", m.name(), "alias", alias); err != nil {
		return err
	}
	owned, err := inspect()
	if err != nil {
		return err
	}
	if owned.Index != link.Index || owned.Alias != alias {
		return fmt.Errorf("%w: ownership tag not confirmed after link set", ErrGREConflict)
	}
	return nil
}

var greIfname = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}$`)

func (m *GREManager) validatePath(ctx context.Context, v greInventory, s GRESpec) (string, error) {
	for _, rule := range v.rules {
		if rule.Priority == m.rulePriority() || rule.Priority == m.rulePriority()+1 {
			continue // Already checked against the persisted ownership record.
		}
		if dst, ok := greHost(rule.Dst); ok && (dst == s.InnerLocal || dst == s.InnerPeer) {
			return "", fmt.Errorf("%w: GRE inner address selected by another policy rule", ErrGREConflict)
		}
	}
	for _, route := range v.routes {
		if route.Dev == m.name() || route.Dst == "" || route.Dst == "default" {
			continue
		}
		prefix, err := netip.ParsePrefix(route.Dst)
		if err != nil {
			if addr, ok := greHost(route.Dst); ok {
				prefix = netip.PrefixFrom(addr, 32)
			}
		}
		if prefix.IsValid() && prefix.Bits() != 0 &&
			(prefix.Contains(s.InnerLocal) || prefix.Contains(s.InnerPeer)) {
			return "", fmt.Errorf("%w: GRE inner address overlaps an existing route", ErrGREConflict)
		}
	}
	for _, link := range v.links {
		if link.Name != m.name() && link.Info.Kind == "gre" &&
			link.Info.Data.Local == s.OuterLocal.String() && link.Info.Data.Peer == s.OuterPeer.String() {
			return "", fmt.Errorf("%w: GRE endpoint pair already used", ErrGREConflict)
		}
	}
	for _, iface := range v.addrs {
		if iface.Name == m.name() {
			continue
		}
		for _, row := range iface.Addrs {
			addr, err := netip.ParseAddr(row.Local)
			if err != nil || !addr.Is4() || row.Bits < 0 || row.Bits > 32 {
				return "", fmt.Errorf("%w: malformed IPv4 inventory", ErrGREConflict)
			}
			prefix := netip.PrefixFrom(addr, row.Bits)
			if prefix.Contains(s.InnerLocal) || prefix.Contains(s.InnerPeer) {
				return "", fmt.Errorf("%w: GRE inner address overlaps a local subnet", ErrGREConflict)
			}
		}
	}
	var paths []greRoute
	if err := m.inspect(ctx, &paths, "-j", "-4", "route", "get", s.OuterPeer.String(), "from", s.OuterLocal.String()); err != nil {
		return "", fmt.Errorf("%w: resolve IPv4 underlay: %w", ErrGREUnsupported, err)
	}
	if len(paths) != 1 || !greIfname.MatchString(paths[0].Dev) || paths[0].Dev == "lo" {
		return "", fmt.Errorf("%w: no distinct IPv4 underlay", ErrGREUnsupported)
	}
	for _, link := range v.links {
		if link.Name == paths[0].Dev && link.Info.Kind != "gre" && slices.Contains(link.Flags, "UP") {
			mtu, err := paths[0].pathMTU(link.MTU)
			if err != nil {
				return "", err
			}
			if s.MTU > mtu-greOverhead {
				return "", fmt.Errorf("%w: MTU exceeds known path MTU minus GRE overhead", ErrGREInvalid)
			}
			for _, iface := range v.addrs {
				if iface.Name == link.Name && slices.ContainsFunc(iface.Addrs, func(row greAddressEntry) bool { return row.Local == s.OuterLocal.String() }) {
					return link.Name, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%w: underlay interface or source address unavailable", ErrGREUnsupported)
}

func (m *GREManager) prepared(v greInventory, link greLink, s GRESpec, underlay string) bool {
	if link.Info.Data.Local != s.OuterLocal.String() || link.Info.Data.Peer != s.OuterPeer.String() ||
		link.Info.Data.Link != underlay || link.MTU != s.MTU || !slices.Contains(link.Flags, "UP") {
		return false
	}
	for _, iface := range v.addrs {
		if iface.Name != link.Name || len(iface.Addrs) != 1 ||
			iface.Addrs[0].Local != s.InnerLocal.String() || iface.Addrs[0].Bits != 32 {
			continue
		}
		for _, route := range v.routes {
			addr, ok := greHost(route.Dst)
			if route.tableIs(strconv.Itoa(m.table())) && ok && addr == s.InnerPeer && route.Src == s.InnerLocal.String() {
				return true
			}
		}
	}
	return false
}

func (m *GREManager) cleanup(ctx context.Context, state greState) error {
	v, err := m.inventory(ctx)
	if err != nil {
		return err
	}
	link, err := m.owned(v, state)
	if err != nil {
		return err
	}
	policy, err := m.policies(v, state.Policy)
	if err != nil {
		return err
	}
	// Disable lookup before removing the route and interface. Keep the terminal
	// rule until there is no device for an old bound socket to use.
	if policy.lookup {
		if err := m.policy(ctx, *state.Policy, "del", false); err != nil {
			return err
		}
	}
	if link.Name != "" {
		if _, err := m.run(ctx, "link", "delete", "dev", link.Name); err != nil {
			return err
		}
	}
	if policy.guard {
		return m.policy(ctx, *state.Policy, "del", true)
	}
	return nil
}

// Prepare persists the desired revision before the first kernel operation. A
// repeated revision resumes partial work or recreates resources lost on reboot.
func (m *GREManager) Prepare(ctx context.Context, revision uint64, spec GRESpec) (GREPath, error) {
	return m.prepare(ctx, revision, spec, nil)
}

func (m *GREManager) prepare(ctx context.Context, revision uint64, spec GRESpec, fence *GREKernelGate) (GREPath, error) {
	unlock, err := m.lock()
	if err != nil {
		return GREPath{}, err
	}
	defer unlock()
	if err := validateGRE(spec); err != nil {
		return GREPath{}, err
	}
	state, err := m.load()
	if err != nil {
		return GREPath{}, err
	}
	if state.LinkID != uuid.Nil && state.LinkID != spec.LinkID {
		return GREPath{}, fmt.Errorf("%w: slot belongs to another link", ErrGREConflict)
	}
	if revision == 0 || revision < state.Revision || revision != state.Revision && revision <= state.RenewalFloor {
		return GREPath{}, ErrGREStale
	}
	if revision == state.Revision && state.Desired == nil {
		return GREPath{}, ErrGREStale
	}
	if revision == state.Revision && *state.Desired != spec {
		return GREPath{}, fmt.Errorf("%w: revision already has a different intent", ErrGREConflict)
	}
	if err := m.cfg.CanAdmin(); err != nil {
		return GREPath{}, fmt.Errorf("%w: %w", ErrGREUnsupported, err)
	}
	v, err := m.inventory(ctx)
	if err != nil {
		return GREPath{}, err
	}
	link, err := m.owned(v, state)
	if err != nil {
		return GREPath{}, err
	}
	underlay, err := m.validatePath(ctx, v, spec)
	if err != nil {
		return GREPath{}, err
	}
	endpoint := greEndpoints{spec.InnerLocal, spec.InnerPeer}
	policy, err := m.policies(v, state.Policy)
	if err != nil {
		return GREPath{}, err
	}
	if state.Policy != nil && *state.Policy != endpoint {
		if err := m.cleanup(ctx, state); err != nil {
			return GREPath{}, err
		}
		policy, link = grePolicies{}, greLink{}
	}
	if revision > state.Revision || state.Policy == nil {
		if state.Owner == uuid.Nil {
			state.Owner, err = uuid.NewRandom()
			if err != nil {
				return GREPath{}, fmt.Errorf("allocate GRE ownership: %w", err)
			}
		}
		state.Revision, state.Slot, state.LinkID, state.Desired, state.Policy = revision, m.cfg.Slot, spec.LinkID, &spec, &endpoint
		state.Removed = false
		if err := m.save(state); err != nil {
			return GREPath{}, err
		}
	}
	path := GREPath{Interface: m.name(), Table: m.table(), Local: spec.InnerLocal, Peer: spec.InnerPeer, MTU: spec.MTU}
	if fence != nil {
		if err := fence.prepareLocked(ctx, state, path); err != nil {
			return GREPath{}, err
		}
	}
	if err := m.ensurePolicies(ctx, state, policy); err != nil {
		return GREPath{}, err
	}
	if link.Name != "" && m.prepared(v, link, spec, underlay) {
		return path, nil
	}
	if link.Name != "" {
		if _, err := m.run(ctx, "link", "delete", "dev", link.Name); err != nil {
			return GREPath{}, err
		}
	}
	rollback := func(err error) (GREPath, error) {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return GREPath{}, errors.Join(err, m.cleanup(cleanCtx, state))
	}
	if _, err := m.run(ctx, "link", "add", "name", path.Interface, "alias", greAlias(state.Owner), "type", "gre",
		"local", spec.OuterLocal.String(), "remote", spec.OuterPeer.String(), "dev", underlay); err != nil {
		return rollback(fmt.Errorf("%w: create interface: %w", ErrGREUnsupported, err))
	}
	if err := m.confirmCreatedOwner(ctx, state, spec); err != nil {
		return rollback(err)
	}
	commands := [][]string{
		{"-4", "address", "add", netip.PrefixFrom(path.Local, 32).String(), "dev", path.Interface, "noprefixroute"},
		{"link", "set", "dev", path.Interface, "mtu", strconv.Itoa(spec.MTU), "up"},
		{"-4", "route", "add", "table", strconv.Itoa(path.Table), netip.PrefixFrom(path.Peer, 32).String(),
			"dev", path.Interface, "scope", "link", "src", path.Local.String(), "proto", "static"},
	}
	for _, args := range commands {
		if _, err := m.run(ctx, args...); err != nil {
			return rollback(err)
		}
	}
	return path, nil
}

// Verify checks the prepared revision and delegates a tunnel-bound reachability
// check to the caller. An unverified link must never select a Direct fallback.
func (m *GREManager) Verify(ctx context.Context, linkID uuid.UUID, revision uint64, probe func(context.Context, GREPath) error) error {
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	state, err := m.load()
	if err != nil {
		return err
	}
	if linkID != state.LinkID || revision != state.Revision || state.Desired == nil {
		return ErrGREStale
	}
	if probe == nil {
		return ErrGREUnverified
	}
	v, err := m.inventory(ctx)
	if err != nil {
		return err
	}
	link, err := m.owned(v, state)
	if err != nil {
		return err
	}
	spec := *state.Desired
	underlay, err := m.validatePath(ctx, v, spec)
	if err != nil {
		return err
	}
	if link.Name == "" || !m.prepared(v, link, spec, underlay) {
		return ErrGREUnverified
	}
	if err := probe(ctx, GREPath{Interface: m.name(), Table: m.table(), Local: spec.InnerLocal, Peer: spec.InnerPeer, MTU: spec.MTU}); err != nil {
		return fmt.Errorf("%w: %w", ErrGREUnverified, err)
	}
	return nil
}

// Withdraw records a tombstone before removing the interface. The same
// revision can retry cleanup and old Prepare requests cannot resurrect it.
func (m *GREManager) Withdraw(ctx context.Context, linkID uuid.UUID, revision uint64) error {
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	state, err := m.load()
	if err != nil {
		return err
	}
	if linkID == uuid.Nil || state.LinkID != uuid.Nil && state.LinkID != linkID {
		return fmt.Errorf("%w: slot belongs to another link", ErrGREConflict)
	}
	if revision == 0 || revision < state.Revision || revision != state.Revision && revision <= state.RenewalFloor ||
		revision == state.Revision && state.Desired != nil {
		return ErrGREStale
	}
	if err := m.cfg.CanAdmin(); err != nil {
		return fmt.Errorf("%w: %w", ErrGREUnsupported, err)
	}
	if revision > state.Revision {
		if state.Owner == uuid.Nil {
			state.Owner, err = uuid.NewRandom()
			if err != nil {
				return fmt.Errorf("allocate GRE ownership: %w", err)
			}
		}
		state.Revision, state.Slot, state.LinkID, state.Desired = revision, m.cfg.Slot, linkID, nil
		state.Removed = false
		if err := m.save(state); err != nil {
			return err
		}
	}
	if err := m.cleanup(ctx, state); err != nil {
		return err
	}
	if state.Removed {
		return nil
	}
	state.Removed = true
	return m.save(state)
}

// WithdrawalComplete reads the atomic cleanup receipt. The earlier intent
// tombstone alone cannot release a saved drawing to a legacy transport.
func (m *GREManager) WithdrawalComplete(linkID uuid.UUID, revision uint64, local, peer netip.Addr) (bool, error) {
	state, err := m.load()
	if err != nil {
		return false, err
	}
	return state.Removed && state.Desired == nil && state.LinkID == linkID && state.Revision > revision &&
		state.Policy != nil && *state.Policy == (greEndpoints{local, peer}), nil
}
