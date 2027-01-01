package cascades

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

var (
	ErrRegionNoReserve  = errors.New("region has no eligible reserve")
	ErrRegionIneligible = errors.New("node is not eligible for this regional pool")
	ErrRegionChanged    = errors.New("regional proposal changed")
)

// RegionPoolChange operates on one existing direction. A physical member
// never becomes a logical direction, a policy, an entry or a named outbound.
type RegionPoolChange struct {
	CascadeID, DirectionID, RegionID, NodeID uuid.UUID
	Remove                                   bool
}

type RegionPoolPlan struct {
	Change             RegionPoolChange
	Tag                int
	Before, After      []uuid.UUID
	SyncNodes          []uuid.UUID
	Digest             string
	claimBeforeRemoval bool
}

// RegionEvidence is provided by the application from locked Fleet and
// Provisioning state. It is not accepted from the operator.
type RegionEvidence struct {
	ClaimBeforeRemoval bool
	Stamp, NAT         [32]byte
	Until              time.Time
}

func (w *Writer) PreviewRegionPool(ctx context.Context, c RegionPoolChange) (RegionPoolPlan, error) {
	return w.regionPool(ctx, c, "")
}

func (w *Writer) ApplyRegionPool(ctx context.Context, c RegionPoolChange, digest string) error {
	if len(digest) != sha256.Size*2 {
		return ErrRegionChanged
	}
	_, err := w.regionPool(ctx, c, digest)
	return err
}

// A normal edit can change unrelated directions. Replacing an enrolled ID,
// its country or its pool must not bypass the regional approval and fences.
func preserveRegionalPools(managed []uuid.UUID, old Parts, req TopologyMaterialRequest) error {
	for _, id := range managed {
		i := slices.IndexFunc(old.Directions, func(d StoredDirection) bool { return d.ID == id })
		j := slices.IndexFunc(req.DirectionPlans, func(p DirectionPlan) bool { return p.ID == id })
		if i < 0 || j < 0 {
			return ErrRegionChanged
		}
		d, p := old.Directions[i], req.DirectionPlans[j]
		if p.Tag != int(d.Tag) || p.Input.OutboundID != nil || materialString(p.Input.CountryCode) != materialString(d.CountryCode) ||
			!slices.Equal(uniqueTopologyNodes(slices.Clone(p.Input.NodeIDs)), d.NodeIDs) {
			return ErrRegionChanged
		}
	}
	return nil
}

func planRegionPool(row Row, old Parts, c RegionPoolChange) (RegionPoolPlan, TopologyMaterialRequest, error) {
	var zero RegionPoolPlan
	var empty TopologyMaterialRequest
	i := slices.IndexFunc(old.Directions, func(d StoredDirection) bool { return d.ID == c.DirectionID })
	if i < 0 {
		return zero, empty, ErrRegionIneligible
	}
	d := old.Directions[i]
	if d.OutboundID != nil || len(d.NodeIDs) == 0 || slices.Contains(d.NodeIDs, c.NodeID) != c.Remove {
		return zero, empty, ErrRegionIneligible
	}
	after := slices.Clone(d.NodeIDs)
	if c.Remove {
		if len(after) == 1 {
			return zero, empty, ErrRegionNoReserve
		}
		after = slices.DeleteFunc(after, func(id uuid.UUID) bool { return id == c.NodeID })
	} else {
		after = append(after, c.NodeID)
	}
	after = uniqueTopologyNodes(after)
	// Only this member set changes. Reuse the regular validator, physical
	// link limits, projection and issuer without an operator-supplied redraw.
	changed := old
	changed.Directions = slices.Clone(old.Directions)
	changed.Directions[i].NodeIDs = after
	req, err := updateRequest(row.ID, cascadeUpdateRow{Mode: row.Mode, Enabled: row.Enabled, EntryPolicyID: row.EntryPolicyID, NextDirectionTag: row.NextDirectionTag}, changed, input.Update{})
	if err != nil {
		return zero, empty, err
	}
	legs, err := planLegs(req.Positions, req.DirectionPlans)
	if err != nil {
		return zero, empty, err
	}
	if hasGRELeg(legs) {
		return zero, empty, ErrRegionIneligible
	}
	return RegionPoolPlan{Change: c, Tag: int(d.Tag), Before: slices.Clone(d.NodeIDs), After: after, SyncNodes: updatedTopologyMembers(old, req)}, req, nil
}
