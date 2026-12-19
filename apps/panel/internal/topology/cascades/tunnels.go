package cascades

import (
	"fmt"
	"slices"

	"github.com/google/uuid"
)

// tunnelsOf gives the tunnels as the screen sees them, with the open-port answer the
// renderer would give (cascade.mapper.ts:219-250).
func tunnelsOf(positions []Position, directions []Direction, tunnels []StoredTunnel, links []StoredLink) []Tunnel {
	sorted := slices.Clone(tunnels)
	slices.SortStableFunc(sorted, func(a, b StoredTunnel) int { return int(a.Index - b.Index) })
	out := make([]Tunnel, 0, len(sorted))
	for _, t := range sorted {
		network, from, to := tunnelAddresses(t.Index)
		var incoming []StoredLink
		for _, l := range links {
			if l.ToNodeID == t.ToNodeID {
				incoming = append(incoming, l)
			}
		}
		out = append(out, Tunnel{
			FromNodeID:         t.FromNodeID,
			ToNodeID:           t.ToNodeID,
			Iface:              fmt.Sprintf("awg-l%d", t.Index),
			Network:            network,
			FromAddress:        from,
			ToAddress:          to,
			Port:               t.Port,
			PublicLinkPortOpen: !everyLegTunnelled(incoming, positions, directions, sorted),
		})
	}
	return out
}

// everyLegTunnelled is linkInListen answering anything but the wildcard
// (cascade-tunnel.ts:242-250): no leg in, or one leg over the internet, keeps the port open.
func everyLegTunnelled(incoming []StoredLink, positions []Position, directions []Direction, tunnels []StoredTunnel) bool {
	if len(incoming) == 0 {
		return false
	}
	for _, l := range incoming {
		if underlay(positions, directions, l) != "awg" {
			return false
		}
		if !slices.ContainsFunc(tunnels, func(t StoredTunnel) bool { return t.FromNodeID == l.FromNodeID && t.ToNodeID == l.ToNodeID }) {
			return false
		}
	}
	return true
}

// underlay is what one leg rides on (cascade-tunnel.ts:207-226): the last leg by its
// direction, else the last position; a leg between positions by the one it leaves.
func underlay(positions []Position, directions []Direction, l StoredLink) string {
	ordered := slices.Clone(positions)
	slices.SortStableFunc(ordered, func(a, b Position) int { return int(a.Position - b.Position) })
	in := func(ids []uuid.UUID, id uuid.UUID) bool { return slices.Contains(ids, id) }
	of := func(p *LegParams) string {
		if p != nil && p.Underlay != nil {
			return *p.Underlay
		}
		return ""
	}
	if len(ordered) > 0 {
		last := ordered[len(ordered)-1]
		for _, d := range directions {
			if d.Tag != l.DirectionTag {
				continue
			}
			if in(last.NodeIDs, l.FromNodeID) && in(d.NodeIDs, l.ToNodeID) {
				if u := of(d.LinkParams); u != "" {
					return u
				}
				if u := of(last.LinkParams); u != "" {
					return u
				}
				return "direct"
			}
			break
		}
	}
	for step := 0; step+1 < len(ordered); step++ {
		if in(ordered[step].NodeIDs, l.FromNodeID) && in(ordered[step+1].NodeIDs, l.ToNodeID) {
			if u := of(ordered[step].LinkParams); u != "" {
				return u
			}
			return "direct"
		}
	}
	return "direct"
}

// tunnelAddresses is the tunnel's /30 and its two inner addresses: 64 of them per
// third octet, index 0 is 10.67.0.0/30 (cascade-tunnel.ts:55-63).
func tunnelAddresses(index int32) (network, from, to string) {
	third, base := index/64, (index%64)*4
	net := fmt.Sprintf("10.67.%d", third)
	return fmt.Sprintf("%s.%d/30", net, base), fmt.Sprintf("%s.%d", net, base+1), fmt.Sprintf("%s.%d", net, base+2)
}
