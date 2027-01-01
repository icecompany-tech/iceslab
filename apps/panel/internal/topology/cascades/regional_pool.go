package cascades

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	"github.com/jackc/pgx/v5"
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

func (w *Writer) regionPool(ctx context.Context, c RegionPoolChange, expected string) (RegionPoolPlan, error) {
	var plan RegionPoolPlan
	if w == nil || w.db == nil || w.deps.RegionalExit == nil || w.deps.ClaimRegion == nil || w.deps.Effects == nil || c.CascadeID == uuid.Nil || c.RegionID == uuid.Nil || c.NodeID == uuid.Nil || c.DirectionID == uuid.Nil {
		return plan, ErrInvalidWrite
	}
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.Serializable}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if _, err := q.LockCascade(ctx, c.CascadeID); err != nil {
			if cascadeNoRows(err) {
				return ErrNoRow
			}
			return err
		}
		store := NewDBStore(tx)
		row, err := store.CascadeByID(ctx, c.CascadeID)
		if err != nil {
			return err
		}
		if !row.Enabled {
			return ErrRegionIneligible
		}
		parts, err := store.Parts(ctx, []uuid.UUID{c.CascadeID})
		if err != nil {
			return err
		}
		old := parts[c.CascadeID]
		p, req, err := planRegionPool(row, old, c)
		if err != nil {
			return err
		}
		if err = w.deps.Gates.Validate(ctx, tx, req); err != nil {
			return err
		}
		digest, until, err := w.regionDigest(ctx, tx, row, old, &p)
		if err != nil {
			return err
		}
		if expected != "" {
			if digest != expected {
				return ErrRegionChanged
			}
			// Preserve the ACK dependency even when the first pool edit is
			// a removal. The ownership check needs the original membership.
			if p.claimBeforeRemoval {
				if err = w.deps.ClaimRegion(ctx, tx, c.NodeID, c.RegionID, c.DirectionID); err != nil {
					return err
				}
			}
			if err = w.writeTopology(ctx, tx, old, input.Update{}, req); err != nil {
				return err
			}
			for _, id := range p.After {
				if err = w.deps.ClaimRegion(ctx, tx, id, c.RegionID, c.DirectionID); err != nil {
					return err
				}
			}
			if w.deps.RecordRegion != nil {
				if err = w.deps.RecordRegion(ctx, tx, row, p); err != nil {
					return err
				}
			}
		}
		if !time.Now().Before(until) {
			return ErrRegionChanged
		}
		plan = p
		plan.Digest = digest
		return nil
	})
	if err != nil {
		return RegionPoolPlan{}, err
	}
	return plan, nil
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

func (w *Writer) regionDigest(ctx context.Context, tx pgx.Tx, row Row, old Parts, p *RegionPoolPlan) (string, time.Time, error) {
	var until time.Time
	f := fleet.NewNodes(tx)
	data := []any{row, old, p}
	seen := map[[32]byte]bool{}
	country := ""
	for _, d := range old.Directions {
		if d.ID == p.Change.DirectionID && d.CountryCode != nil {
			country = *d.CountryCode
		}
	}
	for _, id := range uniqueTopologyNodes(append(slices.Clone(p.Before), p.After...)) {
		removed := p.Change.Remove && id == p.Change.NodeID
		n, found, err := f.Live(ctx, id)
		if err != nil {
			return "", until, err
		}
		if !found || n.RegionID == nil || *n.RegionID != p.Change.RegionID || n.CountryCode == nil || len(*n.CountryCode) != 2 || (country != "" && country != *n.CountryCode) || (!removed && n.Status != "online") {
			return "", until, ErrRegionIneligible
		}
		country = *n.CountryCode
		proof, ok, err := w.deps.RegionalExit(ctx, tx, id, p.Change.RegionID, p.Change.DirectionID, removed)
		if err != nil {
			return "", until, err
		}
		if !ok || proof.Stamp == ([32]byte{}) {
			return "", until, ErrRegionIneligible
		}
		if removed {
			p.claimBeforeRemoval = proof.ClaimBeforeRemoval
		}
		if !removed || p.claimBeforeRemoval {
			if proof.Until.IsZero() || proof.NAT == ([32]byte{}) || seen[proof.NAT] {
				return "", until, ErrRegionIneligible
			}
			seen[proof.NAT] = true
			if until.IsZero() || proof.Until.Before(until) {
				until = proof.Until
			}
		}
		data = append(data, id, n.RegionID, n.CountryCode, n.Status, n.UpdatedAt, n.Address, proof)
	}
	b, err := json.Marshal(data)
	if err != nil {
		return "", until, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), until, nil
}
