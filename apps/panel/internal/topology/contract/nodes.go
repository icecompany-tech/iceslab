package contract

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

// CascadeRef names a cascade.
type CascadeRef struct {
	ID      uuid.UUID
	Name    string
	Enabled bool
}

// EngineNeed is a core a node keeps because cascades run on it, and which.
type EngineNeed struct {
	Engine   string
	Cascades []CascadeRef
}

// PoliciesOf gives the node policy each asked node runs, nil for none.
func (r *Reader) PoliciesOf(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]*uuid.UUID, error) {
	return r.store.policiesOf(ctx, nodes)
}

// engineNames are ENGINE_NAMES, in their order (packages/shared/src/transport.ts:557).
func engineNames() []string {
	return []string{"xray", "hysteria", "singbox", "amneziawg", "naive", "mieru", "mtproto"}
}

// nativeEngine is nativeEngineFor (packages/shared/src/adapters.ts:10-23).
func nativeEngine(protocol string) string {
	switch protocol {
	case "shadowsocks":
		return "xray"
	case "tuic", "anytls", "shadowtls":
		return "singbox"
	}
	return protocol
}

// CascadeNeeds gives the cores each asked node keeps for the cascades it stands
// in, disabled ones too (node-cascade-needs.ts:30-102): sing-box on any node of a
// cascade with positions or directions, the entry core on position 0, AmneziaWG at
// both ends of a tunnel, xray on every hop of a cascade before the topology tables.
func (r *Reader) CascadeNeeds(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID][]EngineNeed, error) {
	cascades, parts, err := r.store.cascadeParts(ctx, nodes)
	if err != nil {
		return nil, err
	}
	wanted := map[uuid.UUID]bool{}
	for _, n := range nodes {
		wanted[n] = true
	}
	acc := map[uuid.UUID]map[string]map[uuid.UUID]CascadeRef{}
	need := func(node *uuid.UUID, engine string, c CascadeRef) {
		if node == nil || !wanted[*node] {
			return
		}
		if acc[*node] == nil {
			acc[*node] = map[string]map[uuid.UUID]CascadeRef{}
		}
		if acc[*node][engine] == nil {
			acc[*node][engine] = map[uuid.UUID]CascadeRef{}
		}
		acc[*node][engine][c.ID] = c
	}
	for _, c := range cascades {
		ps := parts[c.ID]
		v4 := slices.ContainsFunc(ps, func(p CascadePart) bool { return p.Kind == "position" || p.Kind == "direction" })
		for _, p := range ps {
			switch {
			case v4 && p.Kind == "position":
				need(p.NodeID, "singbox", c)
				if p.Position == 0 {
					entry := "xray"
					if p.EntryProtocol != nil {
						entry = *p.EntryProtocol
					}
					need(p.NodeID, nativeEngine(entry), c)
				}
			case v4 && p.Kind == "direction":
				need(p.NodeID, "singbox", c)
			case !v4 && p.Kind == "hop":
				need(p.NodeID, "xray", c)
			case p.Kind == "tunnel-from" || p.Kind == "tunnel-to":
				need(p.NodeID, "amneziawg", c)
			}
		}
	}
	out := map[uuid.UUID][]EngineNeed{}
	for node, engines := range acc {
		for _, e := range engineNames() {
			refs, ok := engines[e]
			if !ok {
				continue
			}
			list := make([]CascadeRef, 0, len(refs))
			for _, c := range refs {
				list = append(list, c)
			}
			slices.SortStableFunc(list, func(a, b CascadeRef) int { return names.Compare(a.Name, b.Name) })
			out[node] = append(out[node], EngineNeed{Engine: e, Cascades: list})
		}
	}
	return out, nil
}

// CascadePart is one node place of a cascade: a hop, a position (its node nil when
// the position has none), a direction, or an end of a tunnel.
type CascadePart struct {
	Kind          string
	NodeID        *uuid.UUID
	Position      int32
	EntryProtocol *string
}
