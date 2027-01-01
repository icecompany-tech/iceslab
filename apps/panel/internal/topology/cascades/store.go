package cascades

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

type cascadeTx = pgx.Tx
type cascadePool = pgxpool.Pool

func cascadeNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func beginCascadeTx(ctx context.Context, db *pgxpool.Pool, fn func(pgx.Tx) error) error {
	if err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn); err != nil {
		return fmt.Errorf("cascade transaction: %w", err)
	}
	return nil
}

// DBStore reads the module's tables.
type DBStore struct{ queries *sqlcgen.Queries }

// NewDBStore reads through the supplied pool or transaction.
func NewDBStore(db sqlcgen.DBTX) *DBStore { return &DBStore{queries: sqlcgen.New(db)} }

// Cascades reads the table in the ownership order.
func (s *DBStore) Cascades(ctx context.Context) ([]Row, error) {
	rows, err := s.queries.Cascades(ctx)
	if err != nil {
		return nil, fmt.Errorf("cascades: %w", err)
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, Row(r))
	}
	return out, nil
}

// CascadeByID reads one row.
func (s *DBStore) CascadeByID(ctx context.Context, id uuid.UUID) (Row, error) {
	r, err := s.queries.CascadeByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, ErrNoRow
	}
	if err != nil {
		return Row{}, fmt.Errorf("cascade by id: %w", err)
	}
	return Row(r), nil
}

// Parts reads the hops, positions, directions, tunnels and legs of these cascades.
func (s *DBStore) Parts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Parts, error) {
	out := make(map[uuid.UUID]Parts, len(ids))
	edit := func(id uuid.UUID, f func(*Parts)) {
		p := out[id]
		f(&p)
		out[id] = p
	}
	hops, err := s.queries.Hops(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("hops: %w", err)
	}
	for _, h := range hops {
		edit(h.CascadeID, func(p *Parts) {
			p.Hops = append(p.Hops, Hop{ID: h.ID, NodeID: h.NodeID, Position: h.Position, EntryProtocol: h.EntryProtocol, LinkProtocol: h.LinkProtocol})
		})
	}
	positions, err := s.queries.Positions(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("positions: %w", err)
	}
	for _, x := range positions {
		edit(x.CascadeID, func(p *Parts) {
			p.Positions = append(p.Positions, StoredPosition{Position: x.Position, NodeIDs: x.NodeIds, EntryProtocol: x.EntryProtocol, LinkProtocol: x.LinkProtocol, LinkParams: x.LinkParams})
		})
	}
	directions, err := s.queries.Directions(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("directions: %w", err)
	}
	for _, d := range directions {
		edit(d.CascadeID, func(p *Parts) {
			p.Directions = append(p.Directions, StoredDirection{ID: d.ID, Tag: d.Tag, CountryCode: d.CountryCode, NodeIDs: d.NodeIds, OutboundID: d.OutboundID, LinkProtocol: d.LinkProtocol, LinkParams: d.LinkParams, LinkPort: d.LinkPort})
		})
	}
	tunnels, err := s.queries.Tunnels(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("tunnels: %w", err)
	}
	for _, t := range tunnels {
		edit(t.CascadeID, func(p *Parts) {
			p.Tunnels = append(p.Tunnels, StoredTunnel{FromNodeID: t.FromNodeID, ToNodeID: t.ToNodeID, Index: t.Index, Port: t.Port})
		})
	}
	links, err := s.queries.Links(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("links: %w", err)
	}
	for _, l := range links {
		edit(l.CascadeID, func(p *Parts) {
			p.Links = append(p.Links, StoredLink{FromNodeID: l.FromNodeID, ToNodeID: l.ToNodeID, DirectionTag: l.DirectionTag})
		})
	}
	return out, nil
}

func (StoredMaterialIssuer) Issue(ctx context.Context, tx pgx.Tx, req TopologyMaterialRequest) (TopologyMaterials, error) {
	if tx == nil || req.CascadeID == uuid.Nil || len(req.DirectionPlans) != len(req.Directions) {
		return TopologyMaterials{}, ErrInvalidWrite
	}
	for i, plan := range req.DirectionPlans {
		if !reflect.DeepEqual(req.Directions[i], plan.Input) || (plan.Input.ID != nil && *plan.Input.ID != plan.ID) {
			return TopologyMaterials{}, fmt.Errorf("%w: material direction differs from admitted direction", ErrInvalidWrite)
		}
	}
	q := sqlcgen.New(tx)
	legs, err := planLegs(req.Positions, req.DirectionPlans)
	if err != nil {
		return TopologyMaterials{}, fmt.Errorf("plan cascade legs: %w", err)
	}
	if err := requireGREMaterials(req, legs); err != nil {
		return TopologyMaterials{}, err
	}
	legacy, err := planLegacyLegs(req.Mode, req.Hops)
	if err != nil {
		return TopologyMaterials{}, fmt.Errorf("plan legacy cascade legs: %w", err)
	}
	if len(req.Positions) == 0 && len(legacy) == 0 {
		return TopologyMaterials{}, ErrInvalidWrite
	}

	stored, err := readLinkMaterials(ctx, q, req.CascadeID)
	if err != nil {
		return TopologyMaterials{}, err
	}
	links, err := issueLinkMaterials(legs, stored)
	if err != nil {
		return TopologyMaterials{}, err
	}
	var hops []HopMaterial
	if len(legacy) > 0 {
		savedHops, err := readLegacyMaterials(ctx, q, req.CascadeID)
		if err != nil {
			return TopologyMaterials{}, err
		}
		hops, err = issueHopMaterials(legacy, savedHops)
		if err != nil {
			return TopologyMaterials{}, err
		}
	}
	tunnels, dropped, err := issueTunnelMaterials(ctx, q, req.CascadeID, legs)
	if err != nil {
		return TopologyMaterials{}, err
	}
	return TopologyMaterials{Hops: hops, Links: links, Tunnels: tunnels, DroppedTunnelIDs: dropped}, nil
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
			return fmt.Errorf("lock regional cascade: %w", err)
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
			return fmt.Errorf("validate regional topology: %w", err)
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
		return RegionPoolPlan{}, fmt.Errorf("regional pool transaction: %w", err)
	}
	return plan, nil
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
			return "", until, fmt.Errorf("read regional node: %w", err)
		}
		if !found || n.RegionID == nil || *n.RegionID != p.Change.RegionID || n.CountryCode == nil || len(*n.CountryCode) != 2 || (country != "" && country != *n.CountryCode) || (!removed && n.Status != "online") {
			return "", until, ErrRegionIneligible
		}
		country = *n.CountryCode
		proof, ok, err := w.deps.RegionalExit(ctx, tx, id, p.Change.RegionID, p.Change.DirectionID, removed)
		if err != nil {
			return "", until, fmt.Errorf("check regional exit evidence: %w", err)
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
		return "", until, fmt.Errorf("encode regional pool digest: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), until, nil
}
