package chain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/google/uuid"
)

// GREKernelGate fences the inner pair for a single GRE leg, including sockets
// owned by the external chain process. Manager's lock covers all its state and
// nft transactions. A removed leg retains its closed fence.
type GREKernelGate struct {
	manager  *GREManager
	spec     GRESpec
	run      func(context.Context, string, ...string) ([]byte, error)
	revision uint64
	limit    time.Time
	selected bool
}

func NewGREKernelGate(manager *GREManager, spec GRESpec) (*GREKernelGate, error) {
	if manager == nil {
		return nil, ErrGREInvalid
	}
	if err := validateGRE(spec); err != nil {
		return nil, err
	}
	return &GREKernelGate{manager: manager, spec: spec, run: runGRENFT}, nil
}

func runGRENFT(ctx context.Context, input string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "nft", args...)
	cmd.Env = append(os.Environ(), "TZ=UTC")
	cmd.Stdin = strings.NewReader(input)
	return cmd.CombinedOutput()
}

func (g *GREKernelGate) owns(state greState) bool {
	return state.LinkID == g.spec.LinkID && state.Owner != uuid.Nil && state.Policy != nil &&
		state.Policy.Local == g.spec.InnerLocal && state.Policy.Peer == g.spec.InnerPeer
}

func (g *GREKernelGate) prepareLocked(ctx context.Context, state greState, path GREPath) error {
	if !g.owns(state) || !g.matches(path) {
		return ErrGREConflict
	}
	if err := g.replace(ctx, state, time.Time{}, true); err != nil {
		return err
	}
	if g.revision != state.Revision {
		g.limit = time.Time{}
	}
	g.revision, g.selected = state.Revision, false
	return nil
}

func (g *GREKernelGate) matches(path GREPath) bool {
	return path.Interface == g.manager.name() && path.Table == g.manager.table() &&
		path.Local == g.spec.InnerLocal && path.Peer == g.spec.InnerPeer
}

func (g *GREKernelGate) SelectGRE(ctx context.Context, path GREPath, deadline time.Time) error {
	unlock, err := g.manager.lock()
	if err != nil {
		return err
	}
	defer unlock()
	state, err := g.manager.load()
	if err != nil {
		return err
	}
	if !g.owns(state) || g.revision != state.Revision || state.Desired == nil || !g.matches(path) {
		return ErrGREStale
	}
	if !g.limit.IsZero() && g.limit.Before(deadline) {
		deadline = g.limit
	}
	if !time.Now().Before(deadline.Truncate(time.Second)) {
		return ErrGREUnverified
	}
	if g.selected && deadline.Equal(g.limit) {
		return nil
	}
	// Remember the cap even if nft commits but the caller loses its response.
	g.limit, g.selected = deadline, false
	if err := g.replace(ctx, state, deadline, false); err != nil {
		return err
	}
	g.selected = true
	return nil
}

func (g *GREKernelGate) BlockGRE(ctx context.Context) error {
	unlock, err := g.manager.lock()
	if err != nil {
		return err
	}
	defer unlock()
	state, err := g.manager.load()
	if err != nil || state.LinkID == uuid.Nil {
		return err
	}
	if !g.owns(state) {
		return ErrGREConflict
	}
	g.selected = false
	// Query and rebuild a previously installed fence on recovery so a live
	// element from the old process is removed before any new preparation.
	return g.replace(ctx, state, time.Time{}, false)
}

func (g *GREKernelGate) verifyActive(ctx context.Context) error {
	unlock, err := g.manager.lock()
	if err != nil {
		return err
	}
	defer unlock()
	state, err := g.manager.load()
	if err != nil {
		return err
	}
	return g.verifyActiveLocked(ctx, state)
}

func (g *GREKernelGate) verifyActiveLocked(ctx context.Context, state greState) error {
	if !g.owns(state) || state.Desired == nil || state.Revision != g.revision || !g.selected ||
		!time.Now().Before(g.limit.Truncate(time.Second)) {
		return ErrGREUnverified
	}
	name, owner := g.tableIdentity(state)
	exists, err := g.inspect(ctx, name, owner)
	if err != nil {
		return err
	}
	if !exists {
		return ErrGREUnverified
	}
	if _, err := g.run(ctx, "", "get", "element", "inet", name, "lease", "{", g.spec.InnerPeer.String(), "}"); err != nil {
		return fmt.Errorf("%w: kernel lease element unavailable: %w", ErrGREUnverified, err)
	}
	if !time.Now().Before(g.limit.Truncate(time.Second)) {
		return ErrGREUnverified
	}
	return nil
}

// reserveRenewal records the high-water mark independently of the forwarding
// revision. It does not write to nft or change the device/policy routes.
func (g *GREKernelGate) reserveRenewal(ctx context.Context, previous, next GREAttempt) error {
	unlock, err := g.manager.lock()
	if err != nil {
		return err
	}
	defer unlock()
	state, err := g.manager.load()
	if err != nil {
		return err
	}
	if state.Desired == nil || *state.Desired != previous.Spec || previous.Spec != next.Spec ||
		state.Revision != previous.Revision || next.Revision <= max(state.Revision, state.RenewalFloor) {
		return ErrGREStale
	}
	if err := g.verifyActiveLocked(ctx, state); err != nil {
		return err
	}
	state.RenewalFloor = next.Revision
	return g.manager.save(state)
}

// renew advances the durable revision before one nft transaction over the
// existing owned table. An ambiguous error must make the caller close GRE.
func (g *GREKernelGate) renew(ctx context.Context, previous, next GREAttempt, until time.Time) (bool, error) {
	unlock, err := g.manager.lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	state, err := g.manager.load()
	if err != nil {
		return false, err
	}
	if state.Desired == nil || *state.Desired != previous.Spec || next.Spec != previous.Spec ||
		state.Revision != previous.Revision || state.RenewalFloor != next.Revision || next.Revision <= state.Revision ||
		!until.Truncate(time.Second).After(g.limit.Truncate(time.Second)) || until.After(next.ValidUntil) {
		return false, ErrGREStale
	}
	if err := g.verifyActiveLocked(ctx, state); err != nil {
		return false, err
	}
	cutoff := g.limit.Truncate(time.Second)
	if time.Until(cutoff) < time.Second {
		return false, ErrGREUnverified
	}
	ctx, cancel := context.WithDeadline(ctx, cutoff)
	defer cancel()
	state.Revision = next.Revision
	if err := g.manager.save(state); err != nil {
		return true, err
	}
	g.revision, g.limit, g.selected = state.Revision, until, false
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if err := g.replace(ctx, state, until, false); err != nil {
		return true, err
	}
	if err := ctx.Err(); err != nil {
		return true, err
	}
	g.selected = true
	return true, nil
}

func (g *GREKernelGate) tableIdentity(state greState) (string, string) {
	return "iceslab_gre_" + strings.ReplaceAll(g.spec.LinkID.String(), "-", ""),
		fmt.Sprintf("iceslab-gre-v1:%s:%s:%s:%s", state.Owner, g.manager.name(), g.spec.InnerLocal, g.spec.InnerPeer)
}

func (g *GREKernelGate) replace(ctx context.Context, state greState, deadline time.Time, allowCreate bool) error {
	name, owner := g.tableIdentity(state)
	exists, err := g.inspect(ctx, name, owner)
	if err != nil {
		return err
	}
	if !exists && !allowCreate {
		if deadline.IsZero() {
			return nil
		}
		return ErrGREUnverified
	}
	var permit string
	var duration time.Duration
	if !deadline.IsZero() {
		duration = time.Until(deadline.Truncate(time.Second))
		if duration < time.Millisecond || duration > greProofLifetime {
			return ErrGREUnverified
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Truncate(time.Second))
		defer cancel()
		permit = fmt.Sprintf("meta time < %q", deadline.UTC().Format("2006-01-02 15:04:05"))
	}
	batch := g.batch(name, owner, exists, permit, duration)
	if output, err := g.run(ctx, batch, "-f", "-"); err != nil {
		return fmt.Errorf("update GRE packet fence: %w (%s)", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func (g *GREKernelGate) inspect(ctx context.Context, name, owner string) (bool, error) {
	type table struct{ Family, Name, Comment string }
	var tables struct {
		NFTables []struct{ Table *table }
	}
	read := func(args ...string) error {
		output, err := g.run(ctx, "", args...)
		if err != nil {
			return fmt.Errorf("inspect GRE packet fence: %w", err)
		}
		return json.Unmarshal(output, &tables)
	}
	if err := read("-j", "list", "tables"); err != nil {
		return false, err
	}
	for _, item := range tables.NFTables {
		if t := item.Table; t != nil && t.Family == "inet" && t.Name == name {
			tables.NFTables = nil
			if err := read("-j", "list", "table", "inet", name); err != nil {
				return false, err
			}
			for _, row := range tables.NFTables {
				if found := row.Table; found != nil && found.Family == "inet" && found.Name == name && found.Comment == owner {
					return true, nil
				}
			}
			return false, ErrGREConflict
		}
	}
	return false, nil
}

func (g *GREKernelGate) batch(name, owner string, exists bool, permit string, duration time.Duration) string {
	var b strings.Builder
	if exists {
		fmt.Fprintf(&b, "delete table inet %s\n", name)
	}
	fmt.Fprintf(&b, "create table inet %s { comment %q; }\n", name, owner)
	iface, local, peer := g.manager.name(), g.spec.InnerLocal, g.spec.InnerPeer
	if permit != "" {
		fmt.Fprintf(&b, "add set inet %s lease { type ipv4_addr; flags timeout; }\n", name)
		fmt.Fprintf(&b, "add element inet %s lease { %s timeout %dms }\n", name, peer, duration.Milliseconds())
	}
	for _, direction := range []struct {
		hook, device, field string
		from, to            fmt.Stringer
	}{
		{"input", "iifname", "saddr", peer, local},
		{"output", "oifname", "daddr", local, peer},
	} {
		fmt.Fprintf(&b, "add chain inet %[1]s %[2]s { type filter hook %[2]s priority -150; policy accept; }\n", name, direction.hook)
		prefix := fmt.Sprintf("add rule inet %s %s", name, direction.hook)
		onLink := fmt.Sprintf("%s %q", direction.device, iface)
		pair := fmt.Sprintf("ip saddr %s ip daddr %s", direction.from, direction.to)
		fmt.Fprintf(&b, "%s %s %s icmp type { echo-request, echo-reply } return\n", prefix, onLink, pair)
		if permit != "" {
			fmt.Fprintf(&b, "%s %s %s ip protocol { tcp, udp } ip %s @lease %s return\n", prefix, onLink, pair, direction.field, permit)
		}
		fmt.Fprintf(&b, "%s %s drop\n%s %s drop\n", prefix, onLink, prefix, pair)
	}
	// R1's sing-box terminates both connections locally. No IP forwarding
	// through GRE is needed, so forwarding never bypasses the lease.
	fmt.Fprintf(&b, "add chain inet %[1]s forward { type filter hook forward priority -150; policy accept; }\n", name)
	fmt.Fprintf(&b, "add rule inet %[1]s forward iifname %[2]q drop\nadd rule inet %[1]s forward oifname %[2]q drop\n", name, iface)
	fmt.Fprintf(&b, "add rule inet %[1]s forward ip saddr %[2]s ip daddr %[3]s drop\nadd rule inet %[1]s forward ip saddr %[3]s ip daddr %[2]s drop\n", name, local, peer)
	return b.String()
}
