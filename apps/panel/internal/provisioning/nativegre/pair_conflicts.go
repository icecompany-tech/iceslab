package nativegre

import (
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ValidatePairPlan checks a candidate against independent node inventories and
// the journal snapshot of its approved pair. Policies in one plan share its
// tunnel; distinct links reserve independent keys and point-to-point addresses.
// The inventories still account for other pairs and unrelated node resources.
//
// This is a pure check. For admission, hold the allocation lock while reading
// the snapshot, checking the plan and recording its Applying reservation.
func ValidatePairPlan(pair wire.NativeGREPair, resources []wire.NativeGRELocalResources, journal []Record, candidate wire.NativeGREPlan, now time.Time) error {
	if err := candidate.Validate(pair, resources, now); err != nil {
		return fmt.Errorf("validate candidate native GRE plan: %w", err)
	}
	digest, err := candidate.Digest()
	if err != nil {
		return fmt.Errorf("digest candidate native GRE plan: %w", err)
	}

	seen := make(map[uuid.UUID]bool, len(journal))
	entry := wire.NativeGRELocalResources{NodeID: pair.Entry.NodeID}
	exit := wire.NativeGRELocalResources{NodeID: pair.Exit.NodeID}
	for _, row := range journal {
		if seen[row.Plan.LinkID] {
			return fmt.Errorf("duplicate native GRE journal link: %w", ErrStaleRevision)
		}
		seen[row.Plan.LinkID] = true
		if err := validatePairRecord(pair, row); err != nil {
			return err
		}
		if row.Plan.LinkID == candidate.LinkID {
			if err := comparePairRevision(row, candidate, digest); err != nil {
				return err
			}
			// An exact replay owns its own reservations. A new revision can
			// reach this point only after both sides of the old one withdrew.
			continue
		}
		if row.Status != Revoked {
			addPairClaims(&entry, &exit, row.Plan)
		}
	}

	occupied := slices.Clone(resources)
	for i, local := range occupied {
		switch local.NodeID {
		case pair.Entry.NodeID:
			occupied[i] = mergePairClaims(local, entry)
		case pair.Exit.NodeID:
			occupied[i] = mergePairClaims(local, exit)
			if err := validateSNATPrefixes(occupied[i], candidate); err != nil {
				return err
			}
		}
	}
	if err := candidate.Validate(pair, occupied, now); err != nil {
		return fmt.Errorf("native GRE pair reservations: %w", err)
	}
	return nil
}

func validatePairRecord(pair wire.NativeGREPair, row Record) error {
	p := row.Plan
	if p.PairID != pair.ID {
		return fmt.Errorf("foreign native GRE journal record: %w", ErrStaleRevision)
	}
	if p.Entry.NodeID != pair.Entry.NodeID || p.Exit.NodeID != pair.Exit.NodeID {
		return fmt.Errorf("native GRE pair has different journal endpoints: %w: %w", ErrStaleRevision, wire.ErrNativeGREConflict)
	}
	switch row.Status {
	case Applying, Active:
		if row.EntryRevoked || row.ExitRevoked {
			return ErrStaleRevision
		}
	case Revoking:
		if row.EntryRevoked && row.ExitRevoked {
			return ErrStaleRevision
		}
	case Revoked:
		if !row.EntryRevoked || !row.ExitRevoked {
			return ErrStaleRevision
		}
	default:
		return ErrStaleRevision
	}
	if err := verifyStoredDigest(row); err != nil {
		return err
	}
	// An expired or readdressed incumbent can still own resources until
	// both sides acknowledge withdrawal. Validate its original material
	// without treating its original permit as current authorization.
	oldPair := wire.NativeGREPair{ID: p.PairID, Approved: true, Entry: p.Entry.NativeGREPairSide, Exit: p.Exit.NativeGREPairSide}
	assigned := make([]netip.Addr, 0, len(p.Policies))
	for _, policy := range p.Policies {
		assigned = append(assigned, policy.SNAT)
	}
	oldInventory := []wire.NativeGRELocalResources{
		{NodeID: p.Entry.NodeID}, {NodeID: p.Exit.NodeID, AssignedSNAT: assigned},
	}
	if err := p.Validate(oldPair, oldInventory, p.IssuedAt); err != nil {
		return fmt.Errorf("invalid native GRE journal plan: %w", err)
	}
	return nil
}

func comparePairRevision(row Record, candidate wire.NativeGREPlan, digest string) error {
	old, next := revisionNumber(row.Plan.Revision), revisionNumber(candidate.Revision)
	switch {
	case next < old || next == old && digest != row.PlanSHA256:
		return ErrStaleRevision
	case next == old:
		if row.Status == Applying || row.Status == Active {
			return nil
		}
		return ErrWithdrawn
	case row.Status != Revoked:
		return fmt.Errorf("native GRE incumbent awaiting withdrawal: %w", wire.ErrNativeGREConflict)
	default:
		return nil
	}
}

func addPairClaims(entry, exit *wire.NativeGRELocalResources, p wire.NativeGREPlan) {
	entry.Tunnels = append(entry.Tunnels, wire.NativeGRETunnelClaim{LocalOuter: p.Entry.Outer, RemoteOuter: p.Exit.Outer, Key: p.Key})
	exit.Tunnels = append(exit.Tunnels, wire.NativeGRETunnelClaim{LocalOuter: p.Exit.Outer, RemoteOuter: p.Entry.Outer, Key: p.Key})
	entry.Routes = append(entry.Routes, p.Entry.Inner.Masked())
	exit.Routes = append(exit.Routes, p.Exit.Inner.Masked())
	// Keep historic outer endpoint addresses protected when a pair has
	// been readdressed. The tunnel claims still use their exact original tuple.
	entry.Addresses = append(entry.Addresses, p.Entry.Outer, p.Exit.Outer)
	exit.Addresses = append(exit.Addresses, p.Entry.Outer, p.Exit.Outer)
	for _, policy := range p.Policies {
		entry.Routes = append(entry.Routes, policy.Source)
		exit.Routes = append(exit.Routes, policy.Source)
		exit.SNAT = append(exit.SNAT, policy.SNAT)
		entry.Tables = append(entry.Tables, policy.EntryTable)
		exit.Tables = append(exit.Tables, policy.ExitTable)
		entry.Priorities = append(entry.Priorities, policy.EntryPriority)
		exit.Priorities = append(exit.Priorities, policy.ExitPriority)
	}
}

func mergePairClaims(local, claims wire.NativeGRELocalResources) wire.NativeGRELocalResources {
	local.Tunnels = slices.Concat(local.Tunnels, claims.Tunnels)
	local.Routes = slices.Concat(local.Routes, claims.Routes)
	local.Addresses = slices.Concat(local.Addresses, claims.Addresses)
	local.SNAT = slices.Concat(local.SNAT, claims.SNAT)
	local.Tables = slices.Concat(local.Tables, claims.Tables)
	local.Priorities = slices.Concat(local.Priorities, claims.Priorities)
	return local
}

// Other pairs may share a node with either role. Route tables and priorities
// belong to the node, and an egress SNAT address is exclusive there.
func mergeOtherPairClaims(resources []wire.NativeGRELocalResources, row Record) error {
	p := row.Plan
	pair := wire.NativeGREPair{ID: p.PairID, Approved: true, Entry: p.Entry.NativeGREPairSide, Exit: p.Exit.NativeGREPairSide}
	if err := validatePairRecord(pair, row); err != nil {
		return err
	}
	if row.Status == Revoked {
		return nil
	}
	entry := wire.NativeGRELocalResources{NodeID: p.Entry.NodeID}
	exit := wire.NativeGRELocalResources{NodeID: p.Exit.NodeID}
	addPairClaims(&entry, &exit, p)
	for i, local := range resources {
		switch local.NodeID {
		case entry.NodeID:
			resources[i] = mergePairClaims(local, entry)
		case exit.NodeID:
			resources[i] = mergePairClaims(local, exit)
		}
	}
	return nil
}

// The wire validator catches a new route overlapping an old SNAT. Check the
// reverse case too, including independently inventoried non-GRE resources.
func validateSNATPrefixes(exit wire.NativeGRELocalResources, candidate wire.NativeGREPlan) error {
	for _, policy := range candidate.Policies {
		if slices.ContainsFunc(exit.Routes, func(prefix netip.Prefix) bool { return prefix.Contains(policy.SNAT) }) {
			return fmt.Errorf("native GRE SNAT overlaps an occupied prefix: %w", wire.ErrNativeGREConflict)
		}
	}
	return nil
}
