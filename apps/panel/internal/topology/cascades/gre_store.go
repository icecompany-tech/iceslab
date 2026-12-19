package cascades

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const maxGRESlot = 4095

// ErrGREMaterialChanged tells the coordinator to re-read the desired material.
var ErrGREMaterialChanged = errors.New("GRE material revision changed")

// GREPairIntent belongs to a topology write or its two-ended coordinator.
// Addresses must be authenticated node underlay IPv4 addresses.
type GREPairIntent struct {
	From, To           uuid.UUID
	FromOuter, ToOuter netip.Addr
	MTU                int
}

// GREAllocation is a durable GRE allocation. Withdrawn entries retain the
// identity, slot and revision needed to reject delayed apply requests.
type GREAllocation struct {
	CascadeID, LinkID  uuid.UUID
	From, To           uuid.UUID
	FromOuter, ToOuter string
	Slot, MTU          int32
	Revision           int64
	Withdrawn          bool
}

func greAllocation(row sqlcgen.PanelGreLink) GREAllocation {
	return GREAllocation{
		CascadeID: row.CascadeID, LinkID: row.LinkID, From: row.FromNodeID, To: row.ToNodeID,
		FromOuter: row.FromOuter, ToOuter: row.ToOuter, Slot: row.Slot, MTU: row.Mtu,
		Revision: row.Revision, Withdrawn: row.Withdrawn,
	}
}

// GREAllocations returns the complete revision snapshot for one cascade.
func (s *DBStore) GREAllocations(ctx context.Context, cascade uuid.UUID) ([]GREAllocation, error) {
	rows, err := s.queries.GREPairs(ctx, cascade)
	if err != nil {
		return nil, fmt.Errorf("read cascade GRE allocations: %w", err)
	}
	out := make([]GREAllocation, 0, len(rows))
	for _, row := range rows {
		out = append(out, greAllocation(row))
	}
	return out, nil
}

// ReconcileGREMaterials reserves or withdraws the entire desired pair set
// in a single read-committed transaction. The snapshot is an optimistic
// precondition, including tombstones. The cascade version also protects the
// first allocation from a stale topology snapshot. This does not queue a push.
func (w *Writer) ReconcileGREMaterials(ctx context.Context, cascade uuid.UUID, topologyVersion time.Time, expected []GREAllocation, desired []GREPairIntent) ([]GREAllocation, error) {
	if cascade == uuid.Nil || topologyVersion.IsZero() || w == nil || w.db == nil || len(desired) > input.MaxLinks {
		return nil, ErrInvalidWrite
	}
	intents := make(map[nodePair]GREPairIntent, len(desired))
	for _, pair := range desired {
		key := nodePair{pair.From, pair.To}
		if _, exists := intents[key]; exists || !validGREIntent(pair) {
			return nil, fmt.Errorf("%w: invalid or duplicated GRE pair", ErrInvalidWrite)
		}
		intents[key] = pair
	}
	var result []GREAllocation
	err := beginCascadeTx(ctx, w.db, func(tx cascadeTx) error {
		store := NewDBStore(tx)
		q := store.queries
		if _, err := q.LockCascade(ctx, cascade); err != nil {
			if cascadeNoRows(err) {
				return ErrNoRow
			}
			return fmt.Errorf("lock GRE cascade: %w", err)
		}
		row, err := q.CascadeByID(ctx, cascade)
		if err != nil {
			return fmt.Errorf("read GRE cascade: %w", err)
		}
		if !row.UpdatedAt.Equal(topologyVersion) {
			return ErrGREMaterialChanged
		}
		if !row.Enabled && len(desired) != 0 {
			return fmt.Errorf("%w: GRE cascade is disabled", ErrInvalidWrite)
		}
		saved, err := store.GREAllocations(ctx, cascade)
		if err != nil {
			return err
		}
		if sameGREIntent(saved, intents) {
			result = saved
			return nil
		}
		if !slices.Equal(saved, expected) {
			return ErrGREMaterialChanged
		}
		if err := syncGREPairs(ctx, q, cascade, saved, desired, intents, nodePair{}); err != nil {
			return err
		}
		result, err = store.GREAllocations(ctx, cascade)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("reconcile GRE materials: %w", err)
	}
	return result, nil
}

func validGREOuter(ip netip.Addr) bool {
	return ip.Is4() && ip.IsGlobalUnicast() && ip.As4()[0] > 0 && ip.As4()[0] < 240
}

func validGREIntent(pair GREPairIntent) bool {
	return pair.From != uuid.Nil && pair.To != uuid.Nil && pair.From != pair.To &&
		validGREOuter(pair.FromOuter) && validGREOuter(pair.ToOuter) &&
		pair.FromOuter != pair.ToOuter && input.ValidGREMTU(pair.MTU)
}

func matchesGREIntent(row GREAllocation, pair GREPairIntent) bool {
	return !row.Withdrawn && row.FromOuter == pair.FromOuter.String() &&
		row.ToOuter == pair.ToOuter.String() && int(row.MTU) == pair.MTU
}

func sameGREIntent(saved []GREAllocation, intents map[nodePair]GREPairIntent) bool {
	count := 0
	for _, row := range saved {
		if row.Withdrawn {
			continue
		}
		if pair, ok := intents[nodePair{row.From, row.To}]; !ok || !matchesGREIntent(row, pair) {
			return false
		}
		count++
	}
	return count == len(intents)
}

func syncGREPairs(ctx context.Context, q *sqlcgen.Queries, cascade uuid.UUID, saved []GREAllocation, desired []GREPairIntent, intents map[nodePair]GREPairIntent, revise nodePair) error {
	existing := make(map[nodePair]GREAllocation, len(saved))
	for _, row := range saved {
		key := nodePair{row.From, row.To}
		existing[key] = row
		if _, keep := intents[key]; keep || row.Withdrawn {
			continue
		}
		if count, err := q.WithdrawGREPair(ctx, sqlcgen.WithdrawGREPairParams{LinkID: row.LinkID, ExpectedRevision: row.Revision}); err != nil {
			return fmt.Errorf("withdraw GRE pair: %w", err)
		} else if count != 1 {
			return ErrGREMaterialChanged
		}
	}
	var slot int32
	for _, pair := range desired {
		row, exists := existing[nodePair{pair.From, pair.To}]
		if exists {
			if matchesGREIntent(row, pair) && (nodePair{pair.From, pair.To}) != revise {
				continue
			}
			if _, err := q.ReviseGREPair(ctx, sqlcgen.ReviseGREPairParams{
				LinkID: row.LinkID, ExpectedRevision: row.Revision, FromOuter: pair.FromOuter.String(),
				ToOuter: pair.ToOuter.String(), Mtu: int32(pair.MTU),
			}); cascadeNoRows(err) {
				return ErrGREMaterialChanged
			} else if err != nil {
				return fmt.Errorf("revise GRE pair: %w", err)
			}
			continue
		}
		// Hold the panel-wide allocation lock only when new slots are needed.
		if slot == 0 {
			if err := q.LockGRESlots(ctx); err != nil {
				return fmt.Errorf("lock GRE slots: %w", err)
			}
			var err error
			slot, err = q.NextGRESlot(ctx)
			if err != nil {
				return fmt.Errorf("read next GRE slot: %w", err)
			}
		}
		if slot > maxGRESlot {
			return errors.New("GRE slot space exhausted")
		}
		if _, err := q.ReserveGREPair(ctx, sqlcgen.ReserveGREPairParams{
			CascadeID: cascade, FromNodeID: pair.From, ToNodeID: pair.To, LinkID: uuid.New(),
			Slot: slot, FromOuter: pair.FromOuter.String(), ToOuter: pair.ToOuter.String(), Mtu: int32(pair.MTU),
		}); err != nil {
			return fmt.Errorf("reserve GRE pair: %w", err)
		}
		slot++
	}
	return nil
}

// GREMaterials renders one mirrored pair for the coordinator. Withdrawn,
// malformed and foreign ends cannot be turned into an apply payload.
func (a GREAllocation) GREMaterials(node uuid.UUID) (wire.ChainGRETunnel, error) {
	from, fromErr := netip.ParseAddr(a.FromOuter)
	to, toErr := netip.ParseAddr(a.ToOuter)
	if a.Withdrawn || a.LinkID == uuid.Nil || a.Revision <= 0 || a.Slot < 1 || a.Slot > maxGRESlot ||
		fromErr != nil || toErr != nil || !validGREIntent(GREPairIntent{a.From, a.To, from, to, int(a.MTU)}) ||
		(node != a.From && node != a.To) {
		return wire.ChainGRETunnel{}, ErrInvalidWrite
	}
	// Reserve two /32 addresses per slot from a separate 172.23.192.0/19
	// pool. Tombstones keep slots and their addresses out of reuse.
	offset := 2*int(a.Slot) - 1
	local := netip.AddrFrom4([4]byte{172, 23, byte(192 + offset/256), byte(offset % 256)})
	peer := local.Next()
	if local == from || local == to || peer == from || peer == to {
		return wire.ChainGRETunnel{}, ErrInvalidWrite
	}
	if node == a.To {
		from, to = to, from
		local, peer = peer, local
	}
	return wire.ChainGRETunnel{
		LinkID: a.LinkID.String(), Revision: strconv.FormatInt(a.Revision, 10),
		Iface: "gre-l" + strconv.Itoa(int(a.Slot)), LocalOuter: from.String(), RemoteOuter: to.String(),
		LocalInnerCIDR: netip.PrefixFrom(local, 32).String(), RemoteInner: peer.String(), MTU: int(a.MTU),
	}, nil
}
