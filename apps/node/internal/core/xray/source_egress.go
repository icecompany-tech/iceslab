package xray

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

var (
	errSourceScope          = errors.New("personal Xray source requires exactly one existing native VLESS binding")
	errSourceTopology       = errors.New("personal Xray source is incompatible with the current routing")
	errSourceIdentity       = errors.New("personal Xray source requires an exclusive user credential")
	errSourceIPv4           = errors.New("personal Xray source must be an assigned unicast IPv4")
	errSourceLease          = errors.New("personal Xray source lease expired or superseded")
	errExpiredSourceDrawing = errors.New("source drawing expired while being applied")
)

type sourceLease struct {
	revision int64
	deadline time.Time
}

// Each rendering owns a separate cancellation context. A callback can
// terminate its own process group without waiting for management locks.
// A fired timer must never be rearmed.
type sourceProcessClock struct {
	deadline time.Time
	cancel   context.CancelCauseFunc
	timer    *time.Timer
}

func newSourceProcessClock(parent context.Context, deadline time.Time) (context.Context, *sourceProcessClock) {
	ctx, cancel := context.WithCancelCause(parent)
	timer := time.AfterFunc(time.Until(deadline), func() { cancel(context.DeadlineExceeded) })
	return ctx, &sourceProcessClock{deadline: deadline, cancel: cancel, timer: timer}
}

func (c *sourceProcessClock) stop() {
	if c == nil {
		return
	}
	c.timer.Stop()
	c.cancel(context.Canceled)
}

// Called only for a verified, unchanged drawing, under restartMu and mu.
func (c *sourceProcessClock) renew(current, next time.Time) bool {
	// Re-sampling wall time can tighten the monotonic bound even for
	// the same Unix expiry. Re-arm to that bound without restarting all
	// users of an unchanged drawing. Neither instant may have elapsed.
	now := time.Now()
	if c == nil || !c.deadline.Equal(current) || !now.Before(next) || !now.Before(current) {
		return false
	}
	if next.Equal(current) {
		return true
	}
	if !c.timer.Stop() {
		return false
	}
	if now = time.Now(); !now.Before(current) || !now.Before(next) {
		c.cancel(context.DeadlineExceeded)
		return false
	}
	c.deadline = next
	c.timer.Reset(time.Until(next))
	return true
}

// AddUserOnSource applies an explicitly authorized, IPv4-only source to one
// native VLESS binding. This does not provision a lease or assign an IP in Linux.
func (a *Adapter) AddUserOnSource(user core.User, inboundID, localIP string) error {
	return a.addUserOnSource(user, inboundID, localIP, assignedSourceIPv4)
}

// AddUserOnAfterPersonalSource is used by the revisioned server after a
// durable release. Ordinary roster calls still cannot bypass the source fence.
func (a *Adapter) AddUserOnAfterPersonalSource(user core.User, ids, blocked []string) error {
	if !canonicalSourceUUID(user.UserID) || !canonicalSourceUUID(user.XrayUUID) {
		return errSourceIdentity
	}
	if len(ids) == 0 || len(blocked) == 0 {
		return errSourceScope
	}
	for _, id := range ids {
		if !canonicalSourceUUID(id) || slices.Contains(blocked, id) {
			return errSourceScope
		}
	}
	ordered := slices.Clone(ids)
	slices.Sort(ordered)
	return a.addUserWithSourceRelease(user, strings.Join(ordered, ","), true)
}

// AddUserOnSourceLease caps the lifetime of any Xray process that loads the
// personal drawing, including supervisor retries of the same config.
func (a *Adapter) AddUserOnSourceLease(user core.User, inboundID, localIP string, revision int64, deadline time.Time) error {
	if revision <= 0 || !time.Now().Before(deadline) {
		return errSourceLease
	}
	return a.addUserOnSourceWithLease(user, inboundID, localIP, assignedSourceIPv4, sourceLease{revision, deadline})
}

// ExpirePersonalSourceLease removes the expired drawing and restores other
// listeners when restartMu is available. Process cancellation itself is
// governed by the deadline independently of this cleanup.
func (a *Adapter) ExpirePersonalSourceLease(userID string, revision int64) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	current := a.sourceLeases[userID]
	matches := revision > 0 && current.revision == revision && !time.Now().Before(current.deadline)
	a.mu.Unlock()
	if !matches {
		return nil
	}
	return a.withdrawSourceUserLocked(context.Background(), userID)
}

// PersonalSourceIdentityMatches rejects credentials that do not identify a
// held user. An empty volatile roster after agent restart is not a conflict.
func (a *Adapter) PersonalSourceIdentityMatches(user core.User) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	previous, enrolled := a.users[user.UserID]
	return !enrolled || strings.EqualFold(previous.ID, user.XrayUUID)
}

func (a *Adapter) ServesPersonalSource(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return validSourceInbound(a.inbounds[id], id) && !a.chainHolds && a.appliedEntry == nil &&
		supportsSourceTopology(a.cascade, a.policy)
}

func (a *Adapter) SharedSourceReady() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !core.BinaryPresent(a.cfg.BinaryPath) || a.proc == nil || !a.proc.Running() || a.procLifetime == nil ||
		a.procLifetime.Err() != nil || a.chainHolds || a.appliedEntry != nil ||
		!supportsSourceTopology(a.cascade, a.policy) {
		return false
	}
	for id, inbound := range a.inbounds {
		if validSourceInbound(inbound, id) {
			return true
		}
	}
	return false
}

// WithdrawPersonalSource closes a current or pre-transition Xray session. A
// live roster removal alone does not terminate already-authenticated sessions.
func (a *Adapter) WithdrawPersonalSource(user core.User) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	previous, enrolled := a.users[user.UserID]
	if enrolled && !strings.EqualFold(previous.ID, user.XrayUUID) {
		a.mu.Unlock()
		return errSourceIdentity
	}
	if previous.SourceIPv4 != "" {
		a.mu.Unlock()
		return a.withdrawSourceUserLocked(context.Background(), user.UserID)
	}
	if a.sourceRemovalPending[user.UserID] {
		a.mu.Unlock()
		return a.finishSourceWithdrawalLocked(context.Background(), user.UserID)
	}
	a.dropSourceGrantLocked(user.UserID)
	a.mu.Unlock()
	if !enrolled {
		return nil
	}
	return a.applySourceWithdrawalLocked(context.Background())
}

func (a *Adapter) addUserOnSource(user core.User, inboundID, localIP string, assigned func(netip.Addr) bool) error {
	return a.addUserOnSourceWithLease(user, inboundID, localIP, assigned, sourceLease{})
}

func (a *Adapter) addUserOnSourceWithLease(user core.User, inboundID, localIP string, assigned func(netip.Addr) bool, lease sourceLease) error {
	if !canonicalSourceUUID(user.UserID) || !canonicalSourceUUID(user.XrayUUID) {
		return errSourceIdentity
	}
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	ip, validIP := dto.ParsePersonalSourceIPv4(localIP)
	validIP = validIP && assigned(ip)
	ctx := context.Background()

	a.mu.Lock()
	previous, enrolled := a.users[user.UserID]
	if enrolled && !strings.EqualFold(previous.ID, user.XrayUUID) {
		a.mu.Unlock()
		return errSourceIdentity
	}
	if revision := a.sourceRevoked[user.UserID]; revision != 0 && lease.revision <= revision {
		a.mu.Unlock()
		return errSourceLease
	}
	current, hasSource := a.sourceLeases[user.UserID]
	if hasSource {
		if lease.revision < current.revision {
			a.mu.Unlock()
			return errSourceLease
		}
		if lease.revision > 0 && lease.revision == current.revision {
			if lease.deadline.UnixMilli() != current.deadline.UnixMilli() {
				a.mu.Unlock()
				return errSourceLease
			}
			lease.deadline = current.deadline
		}
	}
	if lease.revision > 0 && !time.Now().Before(lease.deadline) {
		a.mu.Unlock()
		return errSourceLease
	}
	desired := xrayClient{ID: user.XrayUUID, Email: user.UserID, Login: user.Username, Inbounds: inboundID, SourceIPv4: ip.String()}
	if enrolled && desired.Login == "" {
		desired.Login = previous.Login
	}
	if hasSource && lease.revision > 0 && lease.revision == current.revision && previous != desired {
		a.mu.Unlock()
		return errSourceLease
	}
	if err := a.checkSourceGrantLocked(desired, previous, enrolled, validIP); err != nil {
		// This attempt identified the current grant. Remove it and install the
		// replay fence atomically, before another roster call can change it.
		if previous.SourceIPv4 != "" {
			a.mu.Unlock()
			return errors.Join(err, a.withdrawSourceUserLocked(ctx, user.UserID))
		}
		if enrolled {
			a.dropSourceGrantLocked(user.UserID)
		}
		a.mu.Unlock()
		if enrolled {
			return errors.Join(err, a.applySourceWithdrawalLocked(ctx))
		}
		return err
	}
	if hasSource && enrolled && previous == desired && a.started {
		before := a.firstSourceDeadlineLocked()
		a.sourceLeases[user.UserID] = lease
		after := a.firstSourceDeadlineLocked()
		if (before.IsZero() || time.Now().Before(before)) &&
			(a.cfg.BinaryPath == "" || a.proc != nil && a.proc.Running() && a.procLifetime != nil && a.procLifetime.Err() == nil &&
				(before.IsZero() && after.IsZero() || a.sourceClock.renew(before, after))) {
			a.mu.Unlock()
			return nil
		}
	}
	a.users[user.UserID] = desired
	if a.sourceLeases == nil {
		a.sourceLeases = make(map[string]sourceLease)
	}
	a.sourceLeases[user.UserID] = lease
	a.fenceSourceReplayLocked(user.UserID)
	a.mu.Unlock()

	if err := a.regenerateLocked(ctx); err != nil {
		// Do not restore a previous ordinary Direct grant when switching this
		// subject to a personal source has failed.
		return errors.Join(err, a.withdrawSourceUserLocked(ctx, user.UserID))
	}
	a.mu.Lock()
	applied, exists := a.sourceLeases[user.UserID]
	a.mu.Unlock()
	if !exists || applied != lease {
		return errSourceLease
	}
	return nil
}

func (a *Adapter) checkSourceGrantLocked(desired, previous xrayClient, enrolled, validIP bool) error {
	if !validIP {
		return errSourceIPv4
	}
	in := a.inbounds[desired.Inbounds]
	if !validSourceInbound(in, desired.Inbounds) || enrolled && previous.Inbounds != desired.Inbounds {
		return errSourceScope
	}
	if a.chainHolds || a.appliedEntry != nil || !supportsSourceTopology(a.cascade, a.policy) {
		return errSourceTopology
	}
	if a.sourceCredentialConflictLocked(desired) {
		return errSourceIdentity
	}
	return nil
}

// Called under restartMu. Restarting keeps an already-authenticated session
// from losing its dedicated routing rule while continuing through Direct.
func (a *Adapter) withdrawSourceUserLocked(ctx context.Context, userID string) error {
	a.mu.Lock()
	user := a.users[userID]
	if user.SourceIPv4 == "" {
		a.mu.Unlock()
		return nil
	}
	before := a.firstSourceDeadlineLocked()
	a.dropSourceGrantLocked(userID)
	after := a.firstSourceDeadlineLocked()
	a.mu.Unlock()
	if handled, err := a.revokeGatedSourceLocked(ctx, user, before, after); handled {
		if err != nil {
			a.markSourceWithdrawalPending(userID)
			a.configPublished = false
			return errors.Join(err, a.Stop(ctx))
		}
		delete(a.sourceRemovalPending, userID)
		return nil
	}
	return a.finishSourceWithdrawalLocked(ctx, userID)
}

func (a *Adapter) markSourceWithdrawalPending(userID string) {
	if a.sourceRemovalPending == nil {
		a.sourceRemovalPending = make(map[string]bool)
	}
	a.sourceRemovalPending[userID] = true
}

func (a *Adapter) finishSourceWithdrawalLocked(ctx context.Context, userID string) error {
	if err := a.applySourceWithdrawalLocked(ctx); err != nil {
		a.markSourceWithdrawalPending(userID)
		return err
	}
	delete(a.sourceRemovalPending, userID)
	return nil
}

// Caller holds a.mu. The user being withdrawn may still have ordinary Direct.
func (a *Adapter) dropSourceGrantLocked(userID string) {
	if lease := a.sourceLeases[userID]; lease.revision > 0 {
		if a.sourceRevoked == nil {
			a.sourceRevoked = make(map[string]int64)
			a.sourceRetiredKeys = make(map[string]string)
		}
		a.sourceRevoked[userID] = max(a.sourceRevoked[userID], lease.revision)
		if user := a.users[userID]; user.ID != "" {
			a.sourceRetiredKeys[strings.ToLower(user.ID)] = userID
		}
	}
	delete(a.users, userID)
	delete(a.sourceLeases, userID)
	a.fenceSourceReplayLocked(userID)
}

func (a *Adapter) fenceSourceReplayLocked(userID string) {
	if a.sourceOnly == nil {
		a.sourceOnly = make(map[string]bool)
	}
	a.sourceOnly[userID] = true
}

// Caller holds restartMu but not a.mu. Stop does not take restartMu.
func (a *Adapter) applySourceWithdrawalLocked(ctx context.Context) error {
	if err := a.regenerateLocked(ctx); err != nil {
		return errors.Join(err, a.Stop(ctx))
	}
	return nil
}

// Called under a.mu. A credential for a personal source must not identify
// another user on any listener, even if that user's rules are ordinary Direct.
func (a *Adapter) sourceCredentialConflictLocked(candidate xrayClient) bool {
	if owner := a.sourceRetiredKeys[strings.ToLower(candidate.ID)]; owner != "" && owner != candidate.Email {
		return true
	}
	for id, user := range a.users {
		if id != candidate.Email && (candidate.SourceIPv4 != "" || user.SourceIPv4 != "") && strings.EqualFold(user.ID, candidate.ID) {
			return true
		}
	}
	return false
}

func (a *Adapter) firstSourceDeadlineLocked() time.Time {
	var first time.Time
	for _, lease := range a.sourceLeases {
		if !lease.deadline.IsZero() && (first.IsZero() || lease.deadline.Before(first)) {
			first = lease.deadline
		}
	}
	return first
}

func (a *Adapter) pruneExpiredSourcesLocked(now time.Time) {
	for id, lease := range a.sourceLeases {
		if lease.revision > 0 && !now.Before(lease.deadline) {
			a.dropSourceGrantLocked(id)
		}
	}
}

func canonicalSourceUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func assignedSourceIPv4(ip netip.Addr) bool {
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			prefix, err := netip.ParsePrefix(addr.String())
			if err == nil && prefix.Addr() == ip {
				return true
			}
		}
	}
	return false
}

func validSourceInbound(in InboundConfig, id string) bool {
	return id != "" && strings.TrimSpace(id) == id && !strings.Contains(id, ",") && in.ID == id &&
		(in.Subprotocol == "" || in.Subprotocol == "vless") && in.Tag != "api-in" && in.Warp == nil
}

func supportsSourceTopology(cascade *CascadeFragments, policy []dto.NodePolicyRule) bool {
	if cascade != nil {
		return false
	}
	for _, rule := range policy {
		if rule.Action.Kind != dto.PolicyActionBlock {
			return false
		}
	}
	return true
}

type sourceEgressDrawing struct {
	outbounds, dnsBlocks, routes []any
}

func drawSourceEgress(inbounds []InboundConfig, users []xrayClient, cascade *CascadeFragments, policy []dto.NodePolicyRule) (sourceEgressDrawing, error) {
	var drawing sourceEgressDrawing
	for _, user := range users {
		if user.SourceIPv4 == "" {
			continue
		}
		if !supportsSourceTopology(cascade, policy) {
			return sourceEgressDrawing{}, errSourceTopology
		}
		ip, validIP := dto.ParsePersonalSourceIPv4(user.SourceIPv4)
		if !validIP || !canonicalSourceUUID(user.Email) || !canonicalSourceUUID(user.ID) {
			return sourceEgressDrawing{}, errSourceIdentity
		}
		var tag string
		for _, in := range inbounds {
			if validSourceInbound(in, user.Inbounds) {
				tag = in.withDefaults().Tag
				break
			}
		}
		if tag == "" || tag == "api-in" {
			return sourceEgressDrawing{}, errSourceScope
		}
		out := "direct-source-" + user.Email
		drawing.outbounds = append(drawing.outbounds, map[string]any{
			"tag": out, "protocol": "freedom", "sendThrough": ip.String(),
		})
		identity := []string{user.Email}
		inbound := []string{tag}
		// Do not divert DNS supplied by this client to the node-wide resolver.
		drawing.dnsBlocks = append(drawing.dnsBlocks,
			map[string]any{"type": "field", "user": identity, "inboundTag": inbound, "protocol": []string{"dns"}, "outboundTag": "blocked"},
			map[string]any{"type": "field", "user": identity, "inboundTag": inbound, "port": "53", "outboundTag": "blocked"},
		)
		// IPIfNonMatch resolves names only if no rule matches. The identity
		// catch-all blocks other destinations and excludes shared Direct.
		drawing.routes = append(drawing.routes,
			map[string]any{"type": "field", "user": identity, "inboundTag": inbound, "ip": []string{"0.0.0.0/0"}, "outboundTag": out},
			map[string]any{"type": "field", "user": identity, "outboundTag": "blocked"},
		)
	}
	return drawing, nil
}

// Recheck after taking restartMu. An ordinary roster update may have queued
// before the source was activated or withdrawn, with an obsolete client copy.
func (a *Adapter) sourceAllowsLiveUserChangeLocked(change userChange) bool {
	for _, client := range []*xrayClient{change.prev, change.next} {
		if client != nil && (client.SourceIPv4 != "" || a.sourceOnly[client.Email] || a.sourceCredentialConflictLocked(*client)) {
			return false
		}
	}
	return true
}
