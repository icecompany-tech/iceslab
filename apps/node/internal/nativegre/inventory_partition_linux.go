package nativegre

import (
	"bytes"
	"context"
	"encoding/hex"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"time"
)

// Bound to the process-local acknowledgements of one installation. Only
// private, corroborated inputs reach the per-object partition readers.
type inventoryOwner struct {
	record  Record
	drawing Drawing
	phase   Phase
	index   int
	alias   string
	objects map[rpdbObject]struct{}
	table   string
	handle  uint64
}

// Inventory is tied to acknowledgements from the same generation. In
// particular, do not reconstruct a drawing from names, a journal row or
// the on-host nft capsule alone.
type inventoryVerifier struct {
	runtime *RecoveredExecutor
	routes  *LinuxRPDB
	fence   *LinuxNFTFence
}

func (v *inventoryVerifier) owners(ctx context.Context) ([]inventoryOwner, error) {
	receipts := v.fence.inventoryReceipts()
	if len(receipts) > 4096 {
		return nil, ErrNativeGREUnready
	}
	owners, err := v.routes.inventoryClaims(receipts)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(owners, func(a, b inventoryOwner) int {
		return bytes.Compare(a.drawing.Fence.Owner.LinkID[:], b.drawing.Fence.Owner.LinkID[:])
	})
	for _, o := range owners {
		if err := v.runtime.checkInventoryOwner(ctx, v.routes, o.drawing, o.phase, inventoryWitness{handle: o.handle, index: o.index}); err != nil {
			return nil, err
		}
	}
	if err := v.confirmRoster(ctx, owners); err != nil {
		return nil, err
	}
	return owners, nil
}

// Never hold either backend mutex across a journal read or an authority
// callback. Treat a partial prepare, opening, or withdrawal as a conflict.
func (f *LinuxNFTFence) inventoryReceipts() map[Slot]nftSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.receipts)
}

func (b *LinuxRPDB) inventoryClaims(receipts map[Slot]nftSnapshot) ([]inventoryOwner, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(receipts) != len(b.owned) {
		return nil, ErrNativeGREConflict
	}
	result := make([]inventoryOwner, 0, len(receipts))
	indices := make(map[int]bool)
	for slot, receipt := range receipts {
		claim := b.owned[slot]
		if claim == nil || claim.pendingDelete != nil || claim.index <= 0 || indices[claim.index] ||
			claim.plan.Owner.Slot != slot || claim.plan.Owner.Generation != b.local.Generation ||
			len(claim.acked) == 0 || len(claim.acked) != len(claim.projection) ||
			receipt.handle == 0 || receipt.capsule.Plan.Owner != claim.plan.Owner {
			return nil, ErrNativeGREConflict
		}
		indices[claim.index] = true
		for _, obj := range claim.projection {
			if _, ok := claim.acked[obj]; !ok {
				return nil, ErrNativeGREConflict
			}
		}
		phase := Prepared
		switch receipt.capsule.State {
		case nftOpened:
			if !receipt.lease || receipt.capsule.IfIndex != claim.index {
				return nil, ErrNativeGREConflict
			}
			phase = Active
		case nftStaged:
			if receipt.lease {
				return nil, ErrNativeGREConflict
			}
		default:
			return nil, ErrNativeGREConflict
		}
		alias, err := GRETunnelAlias(b.id, claim.plan.Owner, claim.plan.Tunnel)
		if err != nil {
			return nil, err
		}
		result = append(result, inventoryOwner{
			drawing: Drawing{Netlink: cloneRPDBPlan(claim.plan), Fence: cloneNFTPlan(receipt.capsule.Plan)},
			phase:   phase, index: claim.index, alias: alias, objects: maps.Clone(claim.acked),
			table: receipt.name, handle: receipt.handle,
		})
	}
	return result, nil
}

// NewRecoveredLinuxInventory connects an installed runtime to a read-only
// source. Ownership proof alone does not enable native forwarding.
func NewRecoveredLinuxInventory(r *RecoveredExecutor, routes *LinuxRPDB) (*LinuxInventory, error) {
	if r == nil || routes == nil || r.Executor == nil || r.journal == nil || r.Executor.journal != r.journal ||
		r.Executor.local != routes.local || r.journal.id != routes.id {
		return nil, ErrNativeGREInvalid
	}
	backend, ok := r.Executor.netlink.(*LinuxNetlink)
	if !ok || backend == nil || backend.routes != routes {
		return nil, ErrNativeGREInvalid
	}
	f, ok := r.fence.(*LinuxNFTFence)
	if !ok || f == nil || r.Executor.fence != f || f.id != routes.id || f.local != routes.local {
		return nil, ErrNativeGREInvalid
	}
	cmd, ok := f.driver.(*LinuxNFTCommand)
	if !ok || cmd == nil || cmd.namespace != f.local.Namespace || cmd.binary != InventoryNFTBinary {
		return nil, ErrNativeGREInvalid
	}
	unlock, err := lockLinuxNetworkNamespace(f.local.Namespace)
	if err != nil {
		return nil, err
	}
	defer unlock()
	e := r.Executor
	e.inventoryMu.Lock()
	defer e.inventoryMu.Unlock()
	if e.inventory != nil {
		current, ok := e.inventory.(*LinuxInventory)
		if !ok || current.verifier.runtime != r || current.verifier.routes != routes {
			return nil, ErrNativeGREConflict
		}
		return current, nil
	}
	source := &LinuxInventory{
		local: f.local, gate: make(chan struct{}, 1), now: time.Now, read: cmd.inventoryResources,
		verifier:  &inventoryVerifier{runtime: r, routes: routes, fence: f},
		partition: cmd.partitionResources,
	}
	e.inventory = source
	return source, nil
}

func (n *LinuxNFTCommand) partitionResources(ctx context.Context, owners []inventoryOwner, f *LinuxNFTFence) ([]NativeGRELocalResources, []nftSnapshot, error) {
	r, err := openGRENetlink(ctx, n.namespace)
	if err != nil {
		return nil, nil, err
	}
	defer r.close()
	links, err := readPartitionLinks(ctx, r, owners)
	if err != nil {
		return nil, nil, err
	}
	routing, err := readPartitionRoutes(ctx, r, owners)
	if err != nil {
		return nil, nil, err
	}
	body, err := n.run(ctx, nil, "-j", "-a", "-nn", "list", "ruleset")
	if err != nil {
		return nil, nil, err
	}
	nat, spent, err := partitionSNAT(ctx, body, owners, f)
	if err != nil {
		return nil, nil, err
	}
	if len(links) != len(owners)+1 || len(routing) != len(links) || len(nat) != len(links) {
		return nil, nil, ErrNativeGREConflict
	}
	for i := range links {
		links[i].Tables = routing[i].Tables
		links[i].Priorities = routing[i].Priorities
		links[i].Routes = routing[i].Routes
		links[i].SNAT = append([]netip.Addr{}, nat[i]...)
		if i != 0 {
			links[i].AssignedSNAT = []netip.Addr{}
		}
	}
	if len(nat[0]) > 0 || !legacyNATClear() {
		links[0].AssignedSNAT = []netip.Addr{}
	}
	return links, spent, nil
}

func (s *LinuxInventory) observe(ctx context.Context) (NativeGRELocalResources, []NativeGREManagedClaim, []NativeGREManagedClaim, error) {
	var empty NativeGRELocalResources
	if s.verifier == nil {
		first, err := s.read(ctx)
		if err != nil {
			return empty, nil, nil, err
		}
		second, err := s.read(ctx)
		if err != nil {
			return empty, nil, nil, err
		}
		if !reflect.DeepEqual(first, second) {
			return empty, nil, nil, ErrNativeGREConflict
		}
		return first, nil, nil, nil
	}
	before, err := s.verifier.owners(ctx)
	if err != nil {
		return empty, nil, nil, err
	}
	first, spent, err := s.partition(ctx, before, s.verifier.fence)
	if err != nil {
		return empty, nil, nil, err
	}
	second, again, err := s.partition(ctx, before, s.verifier.fence)
	if err != nil {
		return empty, nil, nil, err
	}
	if len(first) != len(before)+1 || !reflect.DeepEqual(spent, again) || !reflect.DeepEqual(first, second) {
		return empty, nil, nil, ErrNativeGREConflict
	}
	after, err := s.verifier.owners(ctx)
	if err != nil {
		return empty, nil, nil, err
	}
	if !reflect.DeepEqual(before, after) {
		return empty, nil, nil, ErrNativeGREConflict
	}
	claims := make([]NativeGREManagedClaim, 0, len(before))
	now := s.now()
	for i, o := range before {
		plan := o.drawing.Fence
		owner := plan.Owner
		deadline := plan.ValidUntil
		var activeUntil *time.Time
		if o.phase == Active {
			deadline = deadline.UTC().Truncate(time.Second)
			activeUntil = &deadline
		}
		if !now.Before(deadline) {
			return empty, nil, nil, ErrNativeGREUnready
		}
		part := first[i+1]
		part.NodeID = owner.NodeID
		claims = append(claims, NativeGREManagedClaim{
			LinkID: owner.LinkID, AttemptID: owner.AttemptID, Revision: strconv.FormatUint(owner.Revision, 10),
			PlanSHA256: hex.EncodeToString(owner.Digest[:]), Resources: part, ActiveUntil: activeUntil,
		})
	}
	retained, err := s.verifier.retainedClaims(ctx, spent, &first[0])
	if err != nil {
		return empty, nil, nil, err
	}
	return first[0], claims, retained, nil
}

// With multiple owners a withdrawal can begin while another slot's kernel
// checks are in flight. Read the complete ordered journal under one gate
// after the last check and reject omissions as well as changed records.
func (v *inventoryVerifier) confirmRoster(ctx context.Context, owners []inventoryOwner) error {
	j := v.runtime.journal
	unlock, err := j.take(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if j.head == [32]byte{} {
		return ErrJournalUnavailable
	}
	snap, err := j.readValidated()
	if err != nil {
		return err
	}
	n := 0
	for _, r := range snap.Records {
		if r.Phase == Closed {
			continue
		}
		if n == len(owners) {
			return ErrNativeGREConflict
		}
		o := &owners[n]
		if r.Phase != o.phase || r.Owner != o.drawing.Fence.Owner || !r.ValidUntil.Equal(o.drawing.Fence.ValidUntil) || !v.runtime.Executor.now().Before(r.ValidUntil) {
			return ErrNativeGREConflict
		}
		o.record = r
		n++
	}
	if n != len(owners) {
		return ErrNativeGREConflict
	}
	return ctx.Err()
}

// A closed journal record proves the identity of a residual deny. It
// never authorizes an open or waives unrelated physical conflicts.
func (v *inventoryVerifier) retainedClaims(ctx context.Context, spent []nftSnapshot, general *NativeGRELocalResources) ([]NativeGREManagedClaim, error) {
	if len(spent) == 0 {
		return nil, nil
	}
	if len(spent) > maxJournalRecords {
		return nil, ErrNativeGREConflict
	}
	j := v.runtime.journal
	unlock, err := j.take(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if j.head == [32]byte{} {
		return nil, ErrJournalUnavailable
	}
	state, err := j.readValidated()
	if err != nil {
		return nil, err
	}
	superseded := false
	result := make([]NativeGREManagedClaim, 0, len(spent))
	for _, table := range spent {
		plan := table.capsule.Plan
		o := plan.Owner
		index, found := journalPosition(state.Records, o.LinkID)
		if !found || state.Records[index].Phase != Closed {
			return nil, ErrNativeGREConflict
		}
		// A revoke can overtake Prepare and advance only the tombstone.
		// Keep every old reservation occupied without attributing it to
		// the later attempt, even if the raw addresses happen to match.
		if state.Records[index].Owner.Revision > o.Revision {
			superseded = true
			tun := plan.Tunnel
			general.Tunnels = append(general.Tunnels, NativeGRETunnelClaim{LocalOuter: tun.LocalOuter, RemoteOuter: tun.RemoteOuter, Key: tun.Key})
			general.Routes = append(general.Routes, tun.LocalInner.Masked())
			for _, policy := range plan.Policies {
				general.Routes = append(general.Routes, policy.Source)
				if plan.Side == ExitSide {
					general.SNAT = append(general.SNAT, policy.SNAT)
				}
			}
			continue
		}
		if state.Records[index].Owner != o || !state.Records[index].ValidUntil.Equal(plan.ValidUntil) {
			return nil, ErrNativeGREConflict
		}
		tun := plan.Tunnel
		r := NativeGRELocalResources{NodeID: o.NodeID,
			Tunnels:   []NativeGRETunnelClaim{{LocalOuter: tun.LocalOuter, RemoteOuter: tun.RemoteOuter, Key: tun.Key}},
			Addresses: []netip.Addr{tun.LocalInner.Addr()}, Routes: []netip.Prefix{}, Tables: []uint32{}, Priorities: []uint32{},
			SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{}}
		for _, p := range plan.Policies {
			r.Routes = append(r.Routes, p.Source)
			if plan.Side == ExitSide {
				r.SNAT = append(r.SNAT, p.SNAT)
			}
		}
		result = append(result, NativeGREManagedClaim{LinkID: o.LinkID, AttemptID: o.AttemptID, Revision: strconv.FormatUint(o.Revision, 10),
			PlanSHA256: hex.EncodeToString(o.Digest[:]), Resources: r})
	}
	if superseded {
		general.Tunnels = uniqueClaims(general.Tunnels)
		general.Routes = uniqueClaims(general.Routes)
		general.SNAT = uniqueClaims(general.SNAT)
	}
	return result, nil
}

func uniqueClaims[T comparable](values []T) []T {
	seen := make(map[T]bool, len(values))
	dst := values[:0]
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			dst = append(dst, v)
		}
	}
	return dst
}
