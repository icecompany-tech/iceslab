package mirror

import (
	"fmt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

type routeVariant struct {
	tag   int
	label string
}
type planExit struct {
	key string
	routeVariant
}
type squadAccess struct {
	off     bool
	allowed map[string]bool // nil = no restriction, empty = dangling restriction.
}
type cascadePlan struct {
	name, shape string
	auto, gre   bool
	exits       []planExit
	access      map[string]*squadAccess
}

// A password-based entry has one label, regardless of the VLESS Auto setting.
func (p *cascadePlan) hysteriaLabel() string {
	if p.shape != "directions" || len(p.exits) == 0 {
		return ""
	}
	if len(p.exits) == 1 {
		return p.exits[0].label
	}
	return "⚡ " + p.name + " → Auto"
}

type cascadeIndex struct {
	plans    map[string]*cascadePlan
	policies map[string][]routeVariant
}

func indexCascades(rows []snapshot.CascadeRecord, hosts []snapshot.DirectHost) (*cascadeIndex, error) {
	idx := &cascadeIndex{plans: map[string]*cascadePlan{}, policies: map[string][]routeVariant{}}
	for _, row := range rows {
		if row.Type != "plan" {
			continue
		}
		if _, exists := idx.plans[row.CascadeID]; exists {
			return nil, fmt.Errorf("duplicate cascade plan")
		}
		idx.plans[row.CascadeID] = &cascadePlan{name: row.Name, shape: row.Shape, auto: row.Auto, gre: row.Gre, access: map[string]*squadAccess{}}
	}
	for _, r := range rows {
		if r.Type == "policy" {
			idx.policies[r.SquadID] = append(idx.policies[r.SquadID], routeVariant{r.Tag, r.Name})
			continue
		}
		p := idx.plans[r.CascadeID]
		if p == nil {
			return nil, fmt.Errorf("missing cascade plan for relation")
		}
		switch r.Type {
		case "exit":
			p.exits = append(p.exits, planExit{r.ExitKey, routeVariant{r.Tag, r.Name}})
		case "off", "allow":
			a := p.access[r.SquadID]
			if a == nil {
				a = &squadAccess{}
				p.access[r.SquadID] = a
			}
			if r.Type == "off" {
				a.off = true
				continue
			}
			if a.allowed == nil {
				a.allowed = make(map[string]bool)
			}
			if r.ExitKey != "" {
				a.allowed[r.ExitKey] = true
			}
		}
	}
	for _, h := range hosts {
		if x := h.Extra; x != nil {
			if h.Kind != "unsupported" || h.Shadowsocks != nil || h.Hysteria != nil || h.CascadeID != "" ||
				(x.EntryCascadeID != "" && (x.Kind != "vmess" || idx.plans[x.EntryCascadeID] == nil)) ||
				(h.ChainGate != "" && x.Kind != "amneziawg" && x.Kind != "awg-pending" && x.Kind != "skip") {
				return nil, fmt.Errorf("invalid extra host projection")
			}
		}
		if h.Shadowsocks != nil && (h.Kind != "unsupported" || h.Hysteria != nil || h.CascadeID != "" || h.ChainGate != "" || !h.Shadowsocks.Valid()) {
			return nil, fmt.Errorf("invalid shadowsocks host projection")
		}
		if h.Hysteria != nil && (h.Kind != "unsupported" || h.CascadeID != "") {
			return nil, fmt.Errorf("invalid hysteria host projection")
		}
		if h.ChainGate != "" && (idx.plans[h.ChainGate] == nil || h.Kind != "unsupported") {
			return nil, fmt.Errorf("invalid chain-only entry gate")
		}
		marked := h.Kind == "cascade-vless" || h.Kind == "cascade-trojan"
		if marked != (h.CascadeID != "") || (marked && idx.plans[h.CascadeID] == nil) {
			return nil, fmt.Errorf("incomplete cascade entry")
		}
	}
	return idx, nil
}

// A single speaking squad without ACL rows opens every exit. Policy variants
// still require a grant from a speaking squad with access to the given exit.
func (idx *cascadeIndex) variants(planID string, reach []string) ([]*routeVariant, error) {
	p := idx.plans[planID]
	var speaking []string
	unrestricted := false
	union := make(map[string]bool)
	for _, squad := range reach {
		a := p.access[squad]
		if a != nil && a.off {
			continue
		}
		speaking = append(speaking, squad)
		if a == nil || a.allowed == nil {
			unrestricted = true
		} else {
			for key := range a.allowed {
				union[key] = true
			}
		}
	}
	if len(speaking) == 0 {
		return nil, nil
	}
	policies := func(exits []planExit) []routeVariant {
		if p.gre {
			return nil
		}
		seen := make(map[int]bool)
		var result []routeVariant
		for _, squad := range speaking {
			if a := p.access[squad]; p.shape == "directions" && a != nil && a.allowed != nil {
				permitted := false
				for _, e := range exits {
					if a.allowed[e.key] {
						permitted = true
						break
					}
				}
				if !permitted {
					continue
				}
			}
			for _, policy := range idx.policies[squad] {
				if !seen[policy.tag] {
					seen[policy.tag] = true
					result = append(result, policy)
				}
			}
		}
		return result
	}
	if p.shape == "chain" && !p.gre && len(policies(nil)) == 0 {
		return nil, nil
	}
	var out []*routeVariant
	add := func(base routeVariant, applicable []planExit, auto bool) error {
		if !auto && (base.tag < 1 || base.tag > 255) {
			return ErrDirectUnsupported
		}
		out = append(out, &base)
		for _, policy := range policies(applicable) {
			if policy.tag < 1 || policy.tag > 254 {
				return ErrDirectUnsupported
			}
			tag := policy.tag*256 + base.tag
			if auto {
				tag = 65535 - policy.tag
			}
			out = append(out, &routeVariant{tag, base.label + " · " + policy.label})
		}
		return nil
	}
	if p.auto && p.shape != "chain" && unrestricted && len(p.exits) > 1 {
		if err := add(routeVariant{65535, "⚡ " + p.name + " → Auto"}, p.exits, true); err != nil {
			return nil, err
		}
	}
	for i, e := range p.exits {
		if !unrestricted && !union[e.key] {
			continue
		}
		if err := add(e.routeVariant, p.exits[i:i+1], false); err != nil {
			return nil, err
		}
	}
	return out, nil
}
