package nativegre

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

const maxRouteReceiptBytes = 2048

// RPDBRecoveryAuthority authorizes receipt-backed recovery. It must prove
// exclusive namespace control continuously since the recorded ACKs and
// verify the closed packet fence. The returned lease keeps the scope reserved
// until release. A current namespace pin or matching objects are insufficient.
type RPDBRecoveryAuthority func(ctx context.Context, local Endpoint, id JournalIdentity, plan NetlinkPlan, index int, receipt string) (release func(), err error)

func NewRecoverableLinuxRPDB(local Endpoint, id JournalIdentity, authority RPDBAuthority, recovery RPDBRecoveryAuthority) (*LinuxRPDB, error) {
	if recovery == nil {
		return nil, ErrNativeGREInvalid
	}
	backend, err := NewLinuxRPDB(local, id, authority)
	if err != nil {
		return nil, err
	}
	backend.recoveryAuthority = recovery
	return backend, nil
}

// NewIntentRecoverableLinuxRPDB also enables pre-ACK intent recovery. The
// intent authority must prove continuous sole-writer control since observing
// the scope empty, before the first RPDB write, and a closed packet fence.
func NewIntentRecoverableLinuxRPDB(local Endpoint, id JournalIdentity, authority RPDBAuthority, recovery, intent RPDBRecoveryAuthority) (*LinuxRPDB, error) {
	if intent == nil {
		return nil, ErrNativeGREInvalid
	}
	backend, err := NewRecoverableLinuxRPDB(local, id, authority, recovery)
	if err != nil {
		return nil, err
	}
	backend.intentRecoveryAuthority = intent
	return backend, nil
}

type routeReceipt struct {
	Index            int      `json:"index"`
	Ingress          []string `json:"ingress"`
	ProjectionSHA256 string   `json:"projectionSha256"`
}

func routeProjectionDigest(plan NetlinkPlan) (string, error) {
	if err := validateLinuxProjection(plan); err != nil {
		return "", err
	}
	projection, err := encodeProjection(plan)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(projection))
	return hex.EncodeToString(sum[:]), nil
}

func (r routeReceipt) validateInterfaces(plan NetlinkPlan) (rpdbScope, error) {
	scope, err := validateRPDBPlan(plan, r.Index)
	if err != nil {
		return rpdbScope{}, err
	}
	if len(r.Ingress) != len(plan.Rules) {
		return rpdbScope{}, ErrNativeGREInvalid
	}
	names := make(map[int]string, len(r.Ingress))
	indices := make(map[string]int, len(r.Ingress))
	for i, name := range r.Ingress {
		origin := plan.Rules[i].Ingress
		if !validRPDBIfName(name) || name == "." || name == ".." || name == plan.Tunnel.Name || origin.Local != (name == "lo") {
			return rpdbScope{}, ErrNativeGREInvalid
		}
		if prior, ok := names[origin.Interface]; ok && prior != name {
			return rpdbScope{}, ErrNativeGREInvalid
		}
		if prior, ok := indices[name]; ok && prior != origin.Interface {
			return rpdbScope{}, ErrNativeGREInvalid
		}
		names[origin.Interface], indices[name] = name, origin.Interface
	}
	return scope, nil
}

func (r routeReceipt) objects(plan NetlinkPlan) []rpdbObject {
	objects := make([]rpdbObject, 0, len(plan.Routes)+len(plan.Rules))
	for _, kind := range [...]RouteKind{UnreachableRoute, TunnelRoute} {
		for _, route := range plan.Routes {
			if route.Kind == kind {
				objects = append(objects, routeRPDBObject(route, r.Index))
			}
		}
	}
	for i, rule := range plan.Rules {
		objects = append(objects, ruleRPDBObject(rule, r.Ingress[i]))
	}
	return objects
}

func decodeRouteReceipt(plan NetlinkPlan, raw string) (routeReceipt, rpdbScope, error) {
	var receipt routeReceipt
	if len(raw) == 0 || len(raw) > maxRouteReceiptBytes || json.Unmarshal([]byte(raw), &receipt) != nil {
		return routeReceipt{}, rpdbScope{}, ErrNativeGREInvalid
	}
	canonical, err := json.Marshal(receipt)
	if err != nil || string(canonical) != raw {
		return routeReceipt{}, rpdbScope{}, ErrNativeGREInvalid
	}
	digest, err := routeProjectionDigest(plan)
	if err != nil {
		return routeReceipt{}, rpdbScope{}, err
	}
	if receipt.ProjectionSHA256 != digest {
		return routeReceipt{}, rpdbScope{}, ErrNativeGREConflict
	}
	scope, err := receipt.validateInterfaces(plan)
	if err != nil {
		return routeReceipt{}, rpdbScope{}, err
	}
	return receipt, scope, nil
}

func validateRouteReceipt(plan NetlinkPlan, raw string) error {
	_, _, err := decodeRouteReceipt(plan, raw)
	return err
}

// RouteReceipt reports the complete ordered kernel projection acknowledged
// by this instance. A pending deletion or incomplete ACK set cannot mint one.
func (b *LinuxRPDB) RouteReceipt(plan NetlinkPlan) (string, error) {
	if b == nil || !b.id.contains(plan.Owner.Slot) || plan.Owner.Generation != b.local.Generation {
		return "", ErrNativeGREInvalid
	}
	digest, err := routeProjectionDigest(plan)
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.routeReceiptLocked(plan, digest)
}

func (b *LinuxRPDB) routeReceiptLocked(plan NetlinkPlan, digest string) (string, error) {
	claim := b.owned[plan.Owner.Slot]
	if !matchesReceiptPlan(claim, plan) || claim.pendingDelete != nil ||
		len(claim.projection) != len(plan.Routes)+len(plan.Rules) || len(claim.acked) != len(claim.projection) {
		return "", ErrNativeGREConflict
	}
	receipt := routeReceipt{Index: claim.index, ProjectionSHA256: digest, Ingress: make([]string, len(plan.Rules))}
	for i, obj := range claim.projection[len(plan.Routes):] {
		receipt.Ingress[i] = obj.iif
	}
	if _, err := receipt.validateInterfaces(plan); err != nil {
		return "", ErrNativeGREConflict
	}
	if !slices.Equal(receipt.objects(plan), claim.projection) {
		return "", ErrNativeGREConflict
	}
	for _, obj := range claim.projection {
		if _, ok := claim.acked[obj]; !ok {
			return "", ErrNativeGREConflict
		}
	}
	raw, err := json.Marshal(receipt)
	if err != nil || len(raw) > maxRouteReceiptBytes {
		return "", ErrNativeGREInvalid
	}
	return string(raw), nil
}

func matchesReceiptPlan(claim *rpdbClaim, plan NetlinkPlan) bool {
	return claim != nil && claim.plan.Owner == plan.Owner && claim.plan.Tunnel == plan.Tunnel &&
		slices.Equal(claim.plan.Rules, plan.Rules) && slices.Equal(claim.plan.Routes, plan.Routes)
}

// RemoveWithReceipt removes a previously acknowledged scope. The ordinary
// authority can only remove a live claim or confirm an empty recovered scope.
func (b *LinuxRPDB) RemoveWithReceipt(ctx context.Context, plan NetlinkPlan, raw string) error {
	return b.removeWithRouteRecord(ctx, plan, raw, false)
}

// RemoveWithIntent removes an installation begun after a durable intent
// recorded an empty scope. Cold cleanup requires the separate intent authority.
func (b *LinuxRPDB) RemoveWithIntent(ctx context.Context, plan NetlinkPlan, raw string) error {
	return b.removeWithRouteRecord(ctx, plan, raw, true)
}

func (b *LinuxRPDB) removeWithRouteRecord(ctx context.Context, plan NetlinkPlan, raw string, intent bool) error {
	if b == nil || !b.id.contains(plan.Owner.Slot) {
		return ErrNativeGREInvalid
	}
	plan = cloneRPDBPlan(plan)
	receipt, scope, err := decodeRouteReceipt(plan, raw)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	objects := receipt.objects(plan)
	b.mu.Lock()
	claim, recorded := b.owned[plan.Owner.Slot]
	if recorded && (!matchesReceiptPlan(claim, plan) || claim.index != receipt.Index || !slices.Equal(claim.projection, objects)) {
		b.mu.Unlock()
		return greConflict("RPDB record does not match the process-local projection")
	}
	// An ambiguous add cannot be reconciled against the ACK set alone.
	// Keep its reservation until a fresh guarded dump proves cleanup.
	interrupted := recorded && intent && claim.uncertainPrefix > 0 && b.intentRecoveryAuthority != nil
	b.mu.Unlock()
	if recorded && !interrupted {
		return b.RemoveRecordedRoutes(ctx, plan)
	}

	authority := b.recoveryAuthority
	if intent {
		authority = b.intentRecoveryAuthority
	}
	if authority == nil {
		return b.checkRecordedRoutesAbsent(ctx, plan)
	}
	return b.removeRecoveredRoutes(ctx, plan, receipt.Index, raw, scope, objects, authority, claim)
}

func (b *LinuxRPDB) removeRecoveredRoutes(ctx context.Context, plan NetlinkPlan, index int, raw string, scope rpdbScope, objects []rpdbObject, authority RPDBRecoveryAuthority, pending *rpdbClaim) error {
	alias, err := GRETunnelAlias(b.id, plan.Owner, plan.Tunnel)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	release, err := authority(ctx, b.local, b.id, cloneRPDBPlan(plan), index, raw)
	if err != nil || release == nil {
		if err == nil {
			err = ErrNativeGREUnready
		}
		// Inability to prove historical exclusivity never authorizes an
		// RPDB deletion. A separate present-day read lease can still prove
		// an empty scope before independently guarded link removal.
		if pending != nil || ctx.Err() != nil || release != nil {
			return err
		}
		if absentErr := b.checkRecordedRoutesAbsent(ctx, plan); absentErr != nil {
			return errors.Join(err, absentErr)
		}
		return nil
	}
	defer release()

	b.mu.Lock()
	defer b.mu.Unlock()
	current, exists := b.owned[plan.Owner.Slot]
	if current != pending || exists != (pending != nil) {
		return greConflict("RPDB reservation changed during recovery")
	}
	if pending != nil {
		if pending.uncertainPrefix <= 0 || pending.uncertainPrefix > len(objects) {
			return ErrNativeGREConflict
		}
		objects = objects[:pending.uncertainPrefix]
	}
	for slot, claim := range b.owned {
		if slot == plan.Owner.Slot {
			continue
		}
		if claim == nil || scope.overlaps(claim.scope) {
			return greConflict("recovered RPDB scope is already reserved")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	driver, err := b.open(ctx, b.local.Namespace)
	if err != nil {
		return err
	}
	defer driver.close()
	// Detached IIF is a kernel state flag. As during live removal, only the
	// saved rule with the original IIF name can match after normalization.
	scope.allowDetachedIngress = true
	observed, err := driver.inventory(ctx, scope)
	if err != nil {
		return err
	}
	count := len(observed)
	if count == 0 {
		delete(b.owned, plan.Owner.Slot)
		return ctx.Err()
	}
	// Both an interrupted installation and an interrupted reverse deletion
	// leave a prefix. The scoped dump must contain every row of that prefix
	// and no others. The authority excludes all other writers across retries.
	if count > len(objects) {
		return greConflict("recovered RPDB scope exceeds the recorded projection")
	}
	for _, obj := range objects[:count] {
		if _, ok := observed[obj]; !ok {
			return greConflict("recovered RPDB scope is not a prefix of the recorded projection")
		}
	}
	if err := driver.verifyTunnel(ctx, plan, alias, index, false); err != nil {
		return err
	}
	// Remove rules first and unreachable routes last. Retain no process-local
	// receipt for this recovery, even if a kernel write fails partway.
	for i := count - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		if pending != nil {
			pending.uncertainPrefix = i + 1
		}
		if err := driver.change(ctx, objects[i], false); err != nil {
			return err
		}
	}
	remaining, err := driver.inventory(ctx, scope)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return greConflict("recovered RPDB scope is not empty after cleanup")
	}
	delete(b.owned, plan.Owner.Slot)
	return ctx.Err()
}
