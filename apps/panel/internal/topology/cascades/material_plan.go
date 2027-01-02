package cascades

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

type nodePair struct{ from, to uuid.UUID }
type legKey struct {
	pair nodePair
	tag  int
}
type legPlan struct {
	key              legKey
	port             int
	cell, congestion string
	awg              bool
	greMTU           int
}
type grePairPlan struct {
	pair nodePair
	mtu  int
}

// planGREPairs groups directions that ride the same physical GRE link.
func planGREPairs(legs []legPlan) ([]grePairPlan, error) {
	byPair := make(map[nodePair]int)
	var peers []grePairPlan
	for _, leg := range legs {
		if leg.greMTU == 0 {
			continue
		}
		pair := leg.key.pair
		if mtu, ok := byPair[pair]; ok {
			if mtu != leg.greMTU {
				return nil, fmt.Errorf("%w: inconsistent GRE MTU on the same node pair", ErrInvalidWrite)
			}
			continue
		}
		byPair[pair] = leg.greMTU
		peers = append(peers, grePairPlan{pair: pair, mtu: leg.greMTU})
	}
	return peers, nil
}

type legacyLeg struct {
	pair  nodePair
	owner input.Hop
	port  int
	cell  string
}

func materialString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func legCell(value *string) (string, error) {
	switch materialString(value) {
	case "xray", "vless":
		return "vless", nil
	case "shadowsocks", "hy2", "tuic":
		return *value, nil
	default:
		return "", fmt.Errorf("%w: unsupported cascade link protocol", ErrInvalidWrite)
	}
}

func validEntry(protocol *string) bool {
	switch materialString(protocol) {
	case "xray", "hysteria", "amneziawg":
		return true
	default:
		return false
	}
}

func reservePool(used map[uuid.UUID]bool, pool []uuid.UUID) error {
	if len(pool) == 0 {
		return fmt.Errorf("%w: empty cascade pool", ErrInvalidWrite)
	}
	for _, id := range pool {
		if id == uuid.Nil || used[id] {
			return fmt.Errorf("%w: empty or repeated cascade node", ErrInvalidWrite)
		}
		used[id] = true
	}
	return nil
}

func legOptions(position, direction *input.LinkParams) (congestion string, awg bool, greMTU int, err error) {
	var underlay string
	for _, params := range []*input.LinkParams{position, direction} {
		if params == nil {
			continue
		}
		if params.Congestion != nil {
			congestion = *params.Congestion
		}
		if params.GREMTU != nil && materialString(params.Underlay) != "gre" {
			return "", false, 0, fmt.Errorf("%w: greMtu requires underlay gre", ErrInvalidWrite)
		}
		if params.Underlay != nil {
			underlay = *params.Underlay
			greMTU = 0
			if underlay == "gre" {
				greMTU = input.DefaultGREMTU
				if params.GREMTU != nil {
					greMTU = *params.GREMTU
				}
				if !input.ValidGREMTU(greMTU) {
					return "", false, 0, fmt.Errorf("%w: invalid GRE MTU", ErrInvalidWrite)
				}
			}
		}
	}
	switch congestion {
	case "", "bbr", "cubic", "new_reno":
	default:
		return "", false, 0, fmt.Errorf("%w: unknown congestion control", ErrInvalidWrite)
	}
	switch underlay {
	case "", "direct", "awg", "gre":
		return congestion, underlay == "awg", greMTU, nil
	default:
		return "", false, 0, fmt.Errorf("%w: unknown link underlay", ErrInvalidWrite)
	}
}

// planLegs expands physical pairs only after checking the Fastify pool limits.
// Transit pairs carry one account per direction, including named outbound exits.
func planLegs(positions []input.Position, directions []DirectionPlan) ([]legPlan, error) {
	if len(positions) == 0 && len(directions) == 0 {
		return nil, nil
	}
	if len(positions) == 0 || len(positions) > input.MaxPositions || len(directions) == 0 || len(directions) > input.MaxDirectionTag {
		return nil, fmt.Errorf("%w: invalid cascade dimensions", ErrInvalidWrite)
	}
	sorted := slices.Clone(positions)
	slices.SortFunc(sorted, func(a, b input.Position) int { return cmp.Compare(a.Position, b.Position) })
	used := make(map[uuid.UUID]bool)
	pairs := 0
	cells := make([]string, len(sorted))
	for i, p := range sorted {
		if p.Position != i || (i == 0 && !validEntry(p.EntryProtocol)) || (i > 0 && p.EntryProtocol != nil) {
			return nil, fmt.Errorf("%w: invalid cascade position or entry", ErrInvalidWrite)
		}
		if err := reservePool(used, p.NodeIDs); err != nil {
			return nil, err
		}
		cell, err := legCell(p.LinkProtocol)
		if err != nil {
			return nil, err
		}
		cells[i] = cell
		if i+1 < len(sorted) {
			pairs += len(p.NodeIDs) * len(sorted[i+1].NodeIDs)
			if len(directions) > 1 && cell != "vless" {
				return nil, fmt.Errorf("%w: transit cannot distinguish directions", ErrInvalidWrite)
			}
		}
	}
	last := sorted[len(sorted)-1]
	tags := map[int]bool{}
	directionIDs, outbounds := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, d := range directions {
		if d.ID == uuid.Nil || directionIDs[d.ID] || d.Tag < 1 || d.Tag > input.MaxDirectionTag || tags[d.Tag] {
			return nil, fmt.Errorf("%w: invalid allocated direction identity", ErrInvalidWrite)
		}
		tags[d.Tag], directionIDs[d.ID] = true, true
		if id := d.Input.OutboundID; id != nil {
			if d.Input.LinkParams != nil && materialString(d.Input.LinkParams.Underlay) == "gre" {
				return nil, fmt.Errorf("%w: GRE requires a receiving node", ErrInvalidWrite)
			}
			if *id == uuid.Nil || outbounds[*id] || len(d.Input.NodeIDs) > 0 {
				return nil, fmt.Errorf("%w: invalid outbound direction", ErrInvalidWrite)
			}
			outbounds[*id] = true
		} else if err := reservePool(used, d.Input.NodeIDs); err != nil {
			return nil, err
		}
		pairs += len(last.NodeIDs) * len(d.Input.NodeIDs)
	}
	if pairs > input.MaxLinks {
		return nil, fmt.Errorf("%w: physical link limit exceeded", ErrInvalidWrite)
	}

	var plans []legPlan
	for i, p := range sorted {
		for _, from := range p.NodeIDs {
			for _, d := range directions {
				cell := cells[i]
				var to []uuid.UUID
				var override *input.LinkParams
				if i+1 < len(sorted) {
					to = sorted[i+1].NodeIDs
				} else {
					if d.Input.OutboundID != nil {
						continue
					}
					to, override = d.Input.NodeIDs, d.Input.LinkParams
					if d.Input.LinkProtocol != nil {
						var err error
						cell, err = legCell(d.Input.LinkProtocol)
						if err != nil {
							return nil, err
						}
					}
				}
				congestion, awg, greMTU, err := legOptions(p.LinkParams, override)
				if err != nil {
					return nil, err
				}
				for _, target := range to {
					plans = append(plans, legPlan{key: legKey{pair: nodePair{from, target}, tag: d.Tag}, port: linkPortBase + i, cell: cell, congestion: congestion, awg: awg, greMTU: greMTU})
				}
			}
		}
	}
	return plans, nil
}

func planLegacyLegs(mode string, hops []input.Hop) ([]legacyLeg, error) {
	if len(hops) == 0 {
		return nil, nil
	}
	if len(hops) < 2 || len(hops) > input.MaxHops || (mode != "balancer" && mode != "chain") {
		return nil, fmt.Errorf("%w: invalid legacy cascade dimensions or mode", ErrInvalidWrite)
	}
	sorted := slices.Clone(hops)
	slices.SortFunc(sorted, func(a, b input.Hop) int { return cmp.Compare(a.Position, b.Position) })
	used := make(map[uuid.UUID]bool)
	for i, h := range sorted {
		if h.Position != i || (i == 0 && !validEntry(h.EntryProtocol)) || (i > 0 && h.EntryProtocol != nil) {
			return nil, fmt.Errorf("%w: invalid legacy cascade hop", ErrInvalidWrite)
		}
		if err := reservePool(used, []uuid.UUID{h.NodeID}); err != nil {
			return nil, err
		}
		sending := i == 0 || (mode == "chain" && i < len(sorted)-1)
		if sending != (h.LinkProtocol != nil) {
			return nil, fmt.Errorf("%w: misplaced legacy link protocol", ErrInvalidWrite)
		}
	}
	plans := make([]legacyLeg, 0, len(sorted)-1)
	for i, to := range sorted[1:] {
		from, owner := sorted[i], sorted[i]
		if mode == "balancer" {
			from, owner = sorted[0], to
		}
		cell, err := legCell(from.LinkProtocol)
		if err != nil {
			return nil, err
		}
		plans = append(plans, legacyLeg{nodePair{from.NodeID, to.NodeID}, owner, linkPortBase + i, cell})
	}
	return plans, nil
}
