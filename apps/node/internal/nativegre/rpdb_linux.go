package nativegre

import (
	"context"
	"maps"
	"math"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

type RPDBAction uint8

const (
	RPDBPrepare RPDBAction = iota + 1
	RPDBCheck
	RPDBRemove
	RPDBCheckAbsent
	RPDBRecover
)

// RPDBAuthority pins the dedicated namespace, reserves the plan's tables
// and priorities, and excludes other RPDB writers until release. It must
// establish that no higher-priority policy intercepts the allocation and
// verify a closed packet fence for Prepare and Remove.
type RPDBAuthority func(context.Context, Endpoint, JournalIdentity, NetlinkPlan, int, RPDBAction) (release func(), err error)

// LinuxRPDB owns only the acknowledged writes of this instance. Linux
// route and rule protocol tags cannot prove owner identity after a restart.
// The caller must keep the packet fence closed if those receipts are lost.
type LinuxRPDB struct {
	local                   Endpoint
	id                      JournalIdentity
	authority               RPDBAuthority
	recoveryAuthority       RPDBRecoveryAuthority
	intentRecoveryAuthority RPDBRecoveryAuthority
	open                    func(context.Context, uint64) (rpdbDriver, error)
	mu                      sync.Mutex
	owned                   map[Slot]*rpdbClaim
}

type rpdbDriver interface {
	verifyTunnel(context.Context, NetlinkPlan, string, int, bool) error
	ingress(context.Context, SelectorOrigin) (string, error)
	inventory(context.Context, rpdbScope) (map[rpdbObject]struct{}, error)
	change(context.Context, rpdbObject, bool) error
	close()
}

type rpdbClaim struct {
	plan          NetlinkPlan
	index         int
	scope         rpdbScope
	projection    []rpdbObject
	acked         map[rpdbObject]struct{}
	pendingDelete *rpdbObject
	// Upper bound on the ordered prefix if a write lost its ACK after
	// durable intent. This is never treated as evidence of installation.
	uncertainPrefix int
}

func NewLinuxRPDB(local Endpoint, id JournalIdentity, authority RPDBAuthority) (*LinuxRPDB, error) {
	if !id.valid() || local.Namespace != id.Namespace || local.NodeID != id.NodeID ||
		local.Generation == uuid.Nil || authority == nil {
		return nil, ErrNativeGREInvalid
	}
	return &LinuxRPDB{local: local, id: id, authority: authority,
		open: func(ctx context.Context, ns uint64) (rpdbDriver, error) {
			conn, err := openGRENetlink(ctx, ns)
			if err != nil {
				return nil, err
			}
			return &rpdbKernel{conn}, nil
		},
		owned: make(map[Slot]*rpdbClaim),
	}, nil
}

// PrepareOwnedRoutes installs every unreachable default before forwarding
// routes and installs policy rules last. Only a complete exact replay of
// acknowledged objects is idempotent. Partial state requires cleanup.
func (b *LinuxRPDB) PrepareOwnedRoutes(ctx context.Context, plan NetlinkPlan, ifindex int) error {
	return b.run(ctx, plan, ifindex, RPDBPrepare, nil)
}

func (b *LinuxRPDB) CheckOwnedRoutes(ctx context.Context, plan NetlinkPlan, ifindex int) error {
	return b.run(ctx, plan, ifindex, RPDBCheck, nil)
}

// RemoveOwnedRoutes removes verified rules first and unreachable routes
// last. It may clean a partial set of acknowledged writes, provided the
// entire relevant kernel view matches those receipts. Unowned, modified
// or unconfirmed objects block cleanup.
func (b *LinuxRPDB) RemoveOwnedRoutes(ctx context.Context, plan NetlinkPlan, ifindex int) error {
	return b.run(ctx, plan, ifindex, RPDBRemove, nil)
}

func (b *LinuxRPDB) run(ctx context.Context, plan NetlinkPlan, ifindex int, action RPDBAction, persist func(context.Context, string) error) error {
	return b.runWithReceipt(ctx, plan, ifindex, action, persist, "")
}

// A publication check needs the same live RPDB proof and an exact durable
// receipt under one lock. It refuses contention rather than waiting for a writer.
func (b *LinuxRPDB) runWithReceipt(ctx context.Context, plan NetlinkPlan, ifindex int, action RPDBAction,
	persist func(context.Context, string) error, requiredReceipt string,
) error {
	if action != RPDBRemove && plan.Owner.Generation != b.local.Generation {
		return ErrNativeGREConflict
	}
	alias, err := GRETunnelAlias(b.id, plan.Owner, plan.Tunnel)
	if err != nil {
		return err
	}
	plan = cloneRPDBPlan(plan)
	scope, err := validateRPDBPlan(plan, ifindex)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	release, err := b.authority(ctx, b.local, b.id, cloneRPDBPlan(plan), ifindex, action)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrNativeGREUnready
	}
	defer release()
	if requiredReceipt != "" {
		if !b.mu.TryLock() {
			return ErrNativeGREUnready
		}
	} else {
		b.mu.Lock()
	}
	defer b.mu.Unlock()
	if requiredReceipt != "" && ctx.Err() != nil {
		return ctx.Err()
	}
	r, err := b.open(ctx, b.local.Namespace)
	if err != nil {
		return err
	}
	defer r.close()
	if err := b.apply(ctx, r, plan, alias, scope, ifindex, action, persist); err != nil || requiredReceipt == "" {
		return err
	}
	digest, err := routeProjectionDigest(plan)
	if err != nil {
		return ErrNativeGREConflict
	}
	raw, err := b.routeReceiptLocked(plan, digest)
	if err != nil || raw != requiredReceipt {
		return ErrNativeGREConflict
	}
	return ctx.Err()
}

func cloneRPDBPlan(plan NetlinkPlan) NetlinkPlan {
	plan.Routes, plan.Rules = slices.Clone(plan.Routes), slices.Clone(plan.Rules)
	return plan
}

func (b *LinuxRPDB) apply(ctx context.Context, r rpdbDriver, plan NetlinkPlan, alias string, scope rpdbScope, ifindex int, action RPDBAction, persist func(context.Context, string) error) error {
	slot := plan.Owner.Slot
	claim := b.owned[slot]
	for otherSlot, other := range b.owned {
		if otherSlot != slot && scope.overlaps(other.scope) {
			return greConflict("RPDB allocation is already reserved")
		}
	}
	if claim != nil {
		if action == RPDBCheck && claim.pendingDelete != nil {
			return greConflict("RPDB deletion still requires reconciliation")
		}
		if claim.plan.Owner != plan.Owner || claim.plan.Tunnel != plan.Tunnel || claim.index != ifindex {
			return greConflict("RPDB owner or interface mismatch")
		}
		if (action == RPDBCheck || action == RPDBRemove || claim.pendingDelete != nil) &&
			(!slices.Equal(claim.plan.Rules, plan.Rules) || !slices.Equal(claim.plan.Routes, plan.Routes)) {
			return greConflict("RPDB plan does not match the acknowledged allocation")
		}
		scope = claim.scope
	}
	scope.allowDetachedIngress = action == RPDBRemove
	observed, err := r.inventory(ctx, scope)
	if err != nil {
		return err
	}
	if claim == nil && action == RPDBRemove && len(observed) == 0 {
		return nil
	}
	if claim == nil && (action != RPDBPrepare || len(observed) != 0) {
		return greConflict("RPDB objects lack acknowledged ownership")
	}
	if err := r.verifyTunnel(ctx, plan, alias, ifindex, action != RPDBRemove); err != nil {
		return err
	}
	if claim != nil {
		if err := claim.reconcile(observed); err != nil {
			return err
		}
	}
	if action == RPDBRemove {
		// The original ingress name remains part of the saved kernel rule
		// even when that device is renamed or removed. Do not resolve it again.
		return b.remove(ctx, r, claim, scope)
	}
	projection, err := projectRPDB(ctx, r, plan, ifindex)
	if err != nil {
		return err
	}
	if claim != nil {
		if persist != nil || !slices.Equal(claim.projection, projection) {
			return greConflict("RPDB projection changed for the owner")
		}
		if len(claim.acked) != len(claim.projection) {
			return greConflict("RPDB preparation is incomplete")
		}
		return nil
	}
	if persist != nil {
		if err := persistRouteIntent(ctx, plan, ifindex, projection, persist); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	claim = &rpdbClaim{plan: plan, index: ifindex, scope: scope,
		projection: projection, acked: make(map[rpdbObject]struct{})}
	b.owned[slot] = claim
	for i, obj := range projection {
		if err := r.change(ctx, obj, true); err != nil {
			if persist != nil {
				claim.uncertainPrefix = i + 1
			}
			return err
		}
		claim.acked[obj] = struct{}{}
	}
	return verifyRPDBInventory(ctx, r, claim, scope)
}

func (claim *rpdbClaim) reconcile(observed map[rpdbObject]struct{}) error {
	if maps.Equal(observed, claim.acked) {
		claim.pendingDelete = nil
		return nil
	}
	if pending := claim.pendingDelete; pending != nil {
		remaining := maps.Clone(claim.acked)
		delete(remaining, *pending)
		if maps.Equal(observed, remaining) {
			delete(claim.acked, *pending)
			claim.pendingDelete = nil
			return nil
		}
	}
	return greConflict("RPDB table or priority contains foreign or ambiguous state")
}

func (b *LinuxRPDB) remove(ctx context.Context, r rpdbDriver, claim *rpdbClaim, scope rpdbScope) error {
	for i := len(claim.projection) - 1; i >= 0; i-- {
		obj := claim.projection[i]
		if _, owned := claim.acked[obj]; !owned {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.change(ctx, obj, false); err != nil {
			// This operation may have lost both its ACK and its deadline.
			// A new authority lease must confirm exactly this one deletion.
			claim.pendingDelete = &obj
			return err
		}
		delete(claim.acked, obj)
	}
	if err := verifyRPDBInventory(ctx, r, claim, scope); err != nil {
		return err
	}
	delete(b.owned, claim.plan.Owner.Slot)
	return nil
}

func verifyRPDBInventory(ctx context.Context, r rpdbDriver, claim *rpdbClaim, scope rpdbScope) error {
	actual, err := r.inventory(ctx, scope)
	if err != nil {
		return err
	}
	if !maps.Equal(actual, claim.acked) {
		return greConflict("RPDB mutation read-back mismatch")
	}
	return nil
}

type rpdbScope struct {
	tables, priorities   map[uint32]bool
	allowDetachedIngress bool
}

func (s rpdbScope) overlaps(other rpdbScope) bool {
	for table := range s.tables {
		if other.tables[table] {
			return true
		}
	}
	for priority := range s.priorities {
		if other.priorities[priority] {
			return true
		}
	}
	return false
}

func validateRPDBPlan(plan NetlinkPlan, ifindex int) (rpdbScope, error) {
	scope := rpdbScope{tables: make(map[uint32]bool), priorities: make(map[uint32]bool)}
	if ifindex <= 0 || ifindex > math.MaxInt32 || ifindex == plan.Tunnel.UnderlayIndex ||
		len(plan.Rules) == 0 || len(plan.Rules) > nativeGREMaxPolicies || len(plan.Routes) != 2*len(plan.Rules) {
		return scope, ErrNativeGREInvalid
	}
	rules := make(map[uint32]Rule, len(plan.Rules))
	var selectors []netip.Prefix
	for _, rule := range plan.Rules {
		if !nativeGRERoutingSlot(rule.Table, rule.Priority) || rule.Table == math.MaxUint32 ||
			scope.tables[rule.Table] || scope.priorities[rule.Priority] ||
			rule.Ingress.Interface < 0 || rule.Ingress.Interface > math.MaxInt32 || rule.Ingress.Interface == ifindex {
			return scope, ErrNativeGREInvalid
		}
		from := plan.Owner.Side == EntrySide
		prefix := rule.To
		if from {
			prefix = rule.From
		}
		if !validRPDBSelector(rule, prefix, from) || prefix.Overlaps(plan.Tunnel.LocalInner.Masked()) ||
			prefix.Contains(plan.Tunnel.LocalOuter) || prefix.Contains(plan.Tunnel.RemoteOuter) {
			return scope, ErrNativeGREInvalid
		}
		for _, prior := range selectors {
			if prior.Overlaps(prefix) {
				return scope, ErrNativeGREConflict
			}
		}
		selectors = append(selectors, prefix)
		scope.tables[rule.Table], scope.priorities[rule.Priority] = true, true
		rules[rule.Table] = rule
	}
	type routePair struct{ forward, terminal uint32 }
	metrics := make(map[uint32]routePair, len(plan.Rules))
	for _, route := range plan.Routes {
		rule, exists := rules[route.Table]
		if !exists || route.Metric == 0 {
			return scope, ErrNativeGREInvalid
		}
		pair := metrics[route.Table]
		switch route.Kind {
		case TunnelRoute:
			dest := defaultIPv4
			if plan.Owner.Side == ExitSide {
				dest = rule.To
			}
			if pair.forward != 0 || route.Destination != dest || route.Via != plan.Tunnel.RemoteInner {
				return scope, ErrNativeGREInvalid
			}
			pair.forward = route.Metric
		case UnreachableRoute:
			if pair.terminal != 0 || route.Destination != defaultIPv4 || route.Via.IsValid() {
				return scope, ErrNativeGREInvalid
			}
			pair.terminal = route.Metric
		default:
			return scope, ErrNativeGREInvalid
		}
		metrics[route.Table] = pair
	}
	for table := range scope.tables {
		pair := metrics[table]
		if pair.forward == 0 || pair.terminal <= pair.forward {
			return scope, ErrNativeGREInvalid
		}
	}
	return scope, nil
}

func validRPDBSelector(rule Rule, prefix netip.Prefix, entry bool) bool {
	if !nativeGREIPv4(prefix.Addr()) || prefix.Bits() < 8 || prefix != prefix.Masked() {
		return false
	}
	if entry {
		if rule.To.IsValid() || rule.Ingress.Source != prefix {
			return false
		}
		if rule.Ingress.Local {
			return rule.Ingress.Interface == 0 && prefix.Bits() == 32
		}
		return rule.Ingress.Interface > 0
	}
	return !rule.From.IsValid() && !rule.Ingress.Local && !rule.Ingress.Source.IsValid() && rule.Ingress.Interface > 0
}

func projectRPDB(ctx context.Context, r rpdbDriver, plan NetlinkPlan, ifindex int) ([]rpdbObject, error) {
	result := make([]rpdbObject, 0, len(plan.Routes)+len(plan.Rules))
	for _, kind := range []RouteKind{UnreachableRoute, TunnelRoute} {
		for _, route := range plan.Routes {
			if route.Kind == kind {
				result = append(result, routeRPDBObject(route, ifindex))
			}
		}
	}
	for _, rule := range plan.Rules {
		iif, err := r.ingress(ctx, rule.Ingress)
		if err != nil {
			return nil, err
		}
		result = append(result, ruleRPDBObject(rule, iif))
	}
	return result, nil
}
