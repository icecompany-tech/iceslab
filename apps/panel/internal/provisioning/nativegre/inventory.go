package nativegre

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// InventoryTransport reads the same authenticated endpoints used for commands.
type InventoryTransport interface {
	AgentTransport
	ReadInventory(context.Context, uuid.UUID) (wire.NativeGREInventory, error)
}

type observation struct {
	revision uint64
	digest   [sha256.Size]byte
}

// InventoryWindow is scoped to one attempt, including its pre-commit checks.
// Within an agent generation a revision identifies one immutable observation.
// A fresh Apply still requires current pair approval and both fresh snapshots.
type InventoryWindow struct {
	seen [2]observation
}

func (w *InventoryWindow) Inspect(ctx context.Context, agent InventoryTransport, pair wire.NativeGREPair, plan wire.NativeGREPlan, now func() time.Time) (Admission, error) {
	if agent == nil || now == nil || !pair.Approved || pair.ID == uuid.Nil || pair.ID != plan.PairID || pair.Entry != plan.Entry.NativeGREPairSide || pair.Exit != plan.Exit.NativeGREPairSide || pair.Entry.NodeID == pair.Exit.NodeID {
		return Admission{}, wire.ErrNativeGREInvalid
	}
	var snapshots [2]wire.NativeGREInventory
	for i, end := range [2]wire.NativeGREEnd{plan.Entry, plan.Exit} {
		snap, err := agent.ReadInventory(ctx, end.NodeID)
		if err != nil {
			return Admission{}, fmt.Errorf("read native GRE inventory: %w", err)
		}
		if !snap.NativeGREv1 || snap.Generation != end.Generation {
			return Admission{}, wire.ErrNativeGREUnready
		}
		snapshots[i] = snap
	}
	// Check age again after the second RPC. Neither slow reads nor a partial
	// response may leave usable facts from just one endpoint.
	digest, err := plan.Digest()
	if err != nil {
		return Admission{}, wire.ErrNativeGREInvalid
	}
	at := now()
	var next [2]observation
	var agents [2]wire.NativeGREAgent
	var occupied [2]wire.NativeGRELocalResources
	for i, id := range [2]uuid.UUID{pair.Entry.NodeID, pair.Exit.NodeID} {
		s := snapshots[i]
		if err := s.Validate(id, at); err != nil {
			return Admission{}, wire.ErrNativeGREUnready
		}
		revision, err := strconv.ParseUint(s.Revision, 10, 63)
		if err != nil {
			return Admission{}, wire.ErrNativeGREInvalid
		}
		data, err := json.Marshal(s)
		if err != nil || len(data) > wire.NativeGREInventoryMaxBytes {
			return Admission{}, wire.ErrNativeGREInvalid
		}
		next[i] = observation{revision: revision, digest: sha256.Sum256(data)}
		prev := w.seen[i]
		if revision < prev.revision || (revision == prev.revision && prev != next[i]) {
			return Admission{}, ErrStaleRevision
		}
		resources, err := occupiedResources(s, plan, digest, nil)
		if err != nil {
			return Admission{}, err
		}
		occupied[i] = resources
		agents[i] = wire.NativeGREAgent{NodeID: id, Generation: s.Generation, NativeGREv1: true}
	}
	w.seen = next
	return Admission{Pair: pair, Entry: agents[0], Exit: agents[1], Resources: occupied[:], snapshots: &snapshots}, nil
}

func (a Admission) hasActivePermits(r Record, now time.Time, sides []Side) bool {
	until := r.Plan.ValidUntil.Truncate(time.Second).UTC()
	if a.snapshots == nil || !now.Add(500*time.Millisecond).Before(until) {
		return false
	}
	for _, side := range sides {
		i, end, probe := 0, r.Plan.Entry, r.EntryProbe
		if side == Exit {
			i, end, probe = 1, r.Plan.Exit, r.ExitProbe
		}
		s := a.snapshots[i]
		if !s.NativeGREv1 || s.Generation != end.Generation || s.ObservedAt.Before(probe.ObservedAt) || s.Validate(end.NodeID, now) != nil {
			return false
		}
		if !slices.ContainsFunc(s.Managed, func(claim wire.NativeGREManagedClaim) bool {
			return matchesClaim(claim, r.Plan, r.PlanSHA256) && claim.Resources.NodeID == end.NodeID &&
				claim.ActiveUntil != nil && claim.ActiveUntil.Equal(until) && matchesActiveResources(claim.Resources, r.Plan)
		}) {
			return false
		}
	}
	return true
}

func matchesClaim(claim wire.NativeGREManagedClaim, p wire.NativeGREPlan, digest string) bool {
	return claim.LinkID == p.LinkID && claim.AttemptID == p.AttemptID &&
		claim.Revision == p.Revision && claim.PlanSHA256 == digest
}

// Claims are partitioned at the node. Never subtract a matching value from
// unowned resources. Another object can have the same table or selector.
func occupiedResources(s wire.NativeGREInventory, p wire.NativeGREPlan, digest string, predecessor *Record) (wire.NativeGRELocalResources, error) {
	r := s.Resources
	// Preflight may project this snapshot twice. Preserve the source slices.
	r.Tunnels = slices.Clip(r.Tunnels)
	r.Addresses = slices.Clip(r.Addresses)
	r.Routes = slices.Clip(r.Routes)
	r.Tables = slices.Clip(r.Tables)
	r.Priorities = slices.Clip(r.Priorities)
	r.SNAT = slices.Clip(r.SNAT)
	for _, c := range s.Managed {
		if matchesClaim(c, p, digest) {
			if !matchesPlanResources(c.Resources, p) {
				return wire.NativeGRELocalResources{}, wire.ErrNativeGREConflict
			}
			continue
		}
		appendOccupiedClaim(&r, c.Resources)
	}
	for _, c := range s.Retained {
		if predecessor != nil && c.LinkID == predecessor.Plan.LinkID && c.AttemptID == predecessor.Plan.AttemptID &&
			c.Revision == predecessor.Plan.Revision && c.PlanSHA256 == predecessor.PlanSHA256 {
			if c.Resources.NodeID != s.NodeID || !matchesRetainedResources(c.Resources, predecessor.Plan) {
				return wire.NativeGRELocalResources{}, wire.ErrNativeGREConflict
			}
			continue
		}
		appendOccupiedClaim(&r, c.Resources)
	}
	return r, nil
}

func appendOccupiedClaim(r *wire.NativeGRELocalResources, claim wire.NativeGRELocalResources) {
	r.Tunnels = append(r.Tunnels, claim.Tunnels...)
	r.Addresses = append(r.Addresses, claim.Addresses...)
	r.Routes = append(r.Routes, claim.Routes...)
	r.Tables = append(r.Tables, claim.Tables...)
	r.Priorities = append(r.Priorities, claim.Priorities...)
	r.SNAT = append(r.SNAT, claim.SNAT...)
}

func matchesRetainedResources(r wire.NativeGRELocalResources, p wire.NativeGREPlan) bool {
	end, peer := p.Entry, p.Exit
	exit := r.NodeID == p.Exit.NodeID
	if exit {
		end, peer = peer, end
	}
	tunnel := wire.NativeGRETunnelClaim{LocalOuter: end.Outer, RemoteOuter: peer.Outer, Key: p.Key}
	if r.NodeID != end.NodeID || len(r.Tunnels) != 1 || r.Tunnels[0] != tunnel ||
		len(r.Addresses) != 1 || r.Addresses[0] != end.Inner.Addr() ||
		len(r.Routes) != len(p.Policies) || len(r.Tables) != 0 || len(r.Priorities) != 0 || len(r.AssignedSNAT) != 0 {
		return false
	}
	if (exit && len(r.SNAT) != len(p.Policies)) || (!exit && len(r.SNAT) != 0) {
		return false
	}
	for _, policy := range p.Policies {
		if !slices.Contains(r.Routes, policy.Source) || (exit && !slices.Contains(r.SNAT, policy.SNAT)) {
			return false
		}
	}
	return true
}

func matchesPlanResources(r wire.NativeGRELocalResources, p wire.NativeGREPlan) bool {
	end, peer := p.Entry, p.Exit
	exit := r.NodeID == p.Exit.NodeID
	if exit {
		end, peer = peer, end
	}
	key := wire.NativeGRETunnelClaim{LocalOuter: end.Outer, RemoteOuter: peer.Outer, Key: p.Key}
	if len(r.Tunnels) > 0 && (len(r.Tunnels) != 1 || r.Tunnels[0] != key) {
		return false
	}
	for _, addr := range r.Addresses {
		if addr != end.Inner.Addr() {
			return false
		}
	}
	for _, prefix := range r.Routes {
		if prefix == end.Inner.Masked() || prefix == netip.PrefixFrom(end.Inner.Addr(), 32) {
			continue
		}
		if !exit || !slices.ContainsFunc(p.Policies, func(v wire.NativeGREPolicy) bool { return v.Source == prefix }) {
			return false
		}
	}
	for _, addr := range r.SNAT {
		if !exit || !slices.ContainsFunc(p.Policies, func(v wire.NativeGREPolicy) bool { return v.SNAT == addr }) {
			return false
		}
	}
	for _, table := range r.Tables {
		if !slices.ContainsFunc(p.Policies, func(v wire.NativeGREPolicy) bool {
			if exit {
				return v.ExitTable == table
			}
			return v.EntryTable == table
		}) {
			return false
		}
	}
	for _, priority := range r.Priorities {
		if !slices.ContainsFunc(p.Policies, func(v wire.NativeGREPolicy) bool {
			if exit {
				return v.ExitPriority == priority
			}
			return v.EntryPriority == priority
		}) {
			return false
		}
	}
	return true
}
