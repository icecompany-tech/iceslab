package mirror

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

type routeEntry struct {
	host              *indexedHost
	name, key, suffix string
	routes            []*routeVariant
}

// Rank the canonical host key as JS UTF-16 code units, including flags and
// non-Latin remarks. Start at a tag-specific offset and keep just one holder.
func dealRoutes(entries []routeEntry, group []int, user string) {
	if len(group) < 2 {
		return
	}
	// The JS Map keeps the last endpoint for a key at its original position.
	// A literal pipe in an operator-supplied name or address may join two
	// distinct tuples into the same key. Earlier endpoints keep their offers.
	slots := make(map[string]int, len(group))
	unique := make([]int, 0, len(group))
	for _, i := range group {
		key := entries[i].key
		if slot, ok := slots[key]; ok {
			unique[slot] = i
		} else {
			slots[key] = len(unique)
			unique = append(unique, i)
		}
	}
	if len(unique) < 2 {
		return
	}
	group = unique
	type ranked struct {
		index int
		score float64
		units []uint16
	}
	rank := make([]ranked, 0, len(group))
	for _, i := range group {
		key := entries[i].key
		rank = append(rank, ranked{i, rendezvousScore(user, key, 500), utf16.Encode([]rune(key))})
	}
	sort.Slice(rank, func(i, j int) bool {
		if rank[i].score == rank[j].score {
			return slices.Compare(rank[i].units, rank[j].units) < 0
		}
		return rank[i].score > rank[j].score
	})
	// The cyclic distance from the tag's starting slot selects the first
	// offering entry in one pass over offers, even with disjoint squad ACLs.
	type holder struct{ index, distance int }
	holders := make(map[int]holder)
	for slot, r := range rank {
		for _, v := range entries[r.index].routes {
			distance := (slot - v.tag%len(rank) + len(rank)) % len(rank)
			if best, ok := holders[v.tag]; !ok || distance < best.distance {
				holders[v.tag] = holder{r.index, distance}
			}
		}
	}
	for _, i := range group {
		entries[i].routes = slices.DeleteFunc(entries[i].routes, func(v *routeVariant) bool { return holders[v.tag].index != i })
	}
}

type subscriptionLine struct {
	multiHost bool
	exits     []*routeVariant // Authorized, dealt variants on unexpanded Trojan/VMess.
	name      string
	route     *routeVariant
	host      *indexedHost
}

func (s Subscriber) expandedRows(selected, hosts []*indexedHost, counts map[string]int, names []string) ([]subscriptionLine, error) {
	if !slices.ContainsFunc(hosts, func(h *indexedHost) bool { return h.CascadeID != "" }) {
		rows := make([]subscriptionLine, len(hosts))
		for i, h := range hosts {
			rows[i] = subscriptionLine{name: names[i], host: h, multiHost: counts[h.BindingID] > 1}
		}
		return rows, nil
	}
	reach := make(map[string]map[string]bool)
	for _, h := range selected {
		// A granted HY2 binding on the same node also speaks at an Xray
		// cascade entry. Fastify collects entryReach from all selected bindings.
		if reach[h.NodeID] == nil {
			reach[h.NodeID] = make(map[string]bool)
		}
		for _, sq := range s.reachingSquads(h) {
			reach[h.NodeID][sq] = true
		}
	}
	entries := make([]routeEntry, len(hosts))
	groups := make(map[string][]int)
	nodeRoutes := make(map[string][]*routeVariant)
	for i, h := range hosts {
		e := routeEntry{host: h, name: names[i]}
		if h.CascadeID != "" {
			variants, ok := nodeRoutes[h.NodeID]
			if !ok {
				var speaking []string
				for _, sq := range s.memberships {
					if reach[h.NodeID][sq] {
						speaking = append(speaking, sq)
					}
				}
				var err error
				variants, err = s.routes.variants(h.CascadeID, speaking)
				if err != nil {
					return nil, err
				}
				nodeRoutes[h.NodeID] = variants
			}
			if len(variants) > 0 {
				e.routes = slices.Clone(variants)
				network := h.Link.NetworkName()
				e.key = e.name + "|" + h.Link.Host + "|" + strconv.Itoa(h.Link.Port) + "|" + network
				e.suffix = transportLabel(network)
				if e.suffix == "" {
					e.suffix = e.name
					if counts[h.BindingID] > 1 && h.Remark != "" && h.Remark != "Default" {
						e.suffix = h.Remark
					}
				}
				groups[h.CascadeID] = append(groups[h.CascadeID], i)
			}
		}
		entries[i] = e
	}
	for _, g := range groups {
		dealRoutes(entries, g, s.User.ID)
	}
	labelCounts := make(map[string]int)
	for _, e := range entries {
		for _, v := range e.routes {
			labelCounts[v.label]++
		}
	}
	// Variants belong to an entry node for this request. Two hosts on the
	// same node can retain the same variant when their composite keys collide.
	// Fastify updates that shared label before expanding either endpoint.
	for _, e := range entries {
		for _, v := range e.routes {
			if labelCounts[v.label] > 1 {
				v.label += " · " + e.suffix
			}
		}
	}
	var rows []subscriptionLine
	for _, e := range entries {
		if e.routes != nil && len(e.routes) == 0 {
			continue
		}
		if len(e.routes) == 0 || e.host.Kind != "cascade-vless" {
			rows = append(rows, subscriptionLine{name: e.name, host: e.host, multiHost: counts[e.host.BindingID] > 1, exits: e.routes})
			continue
		}
		for _, v := range e.routes {
			rows = append(rows, subscriptionLine{name: v.label, route: v, host: e.host, multiHost: counts[e.host.BindingID] > 1})
		}
	}
	return rows, nil
}

func (s Subscriber) lineURIs(rows []subscriptionLine, format string, happ bool) ([]string, error) {
	var uris []string
	err := s.visitLineURIs(rows, format, happ, func(_ *indexedHost, uri string) { uris = append(uris, uri) })
	if err != nil {
		return nil, err
	}
	return uris, nil
}

// visitLineURIs exposes the selected host with each rendered line, after
// visibility, duplicate-name selection and tagged credential handling.
func (s Subscriber) visitLineURIs(rows []subscriptionLine, format string, happ bool, emit func(*indexedHost, string)) error {
	var visible []subscriptionLine
	byName := make(map[string]int)
	for _, row := range rows {
		if row.host.Hidden {
			continue
		}
		if s.settings != nil && s.settings.PerNode {
			if i, ok := byName[row.name]; ok {
				if preferLine(row.host, visible[i].host) {
					visible[i] = row
				}
				continue
			}
			byName[row.name] = len(visible)
		}
		visible = append(visible, row)
	}
	for _, row := range visible {
		if !row.host.visible(format) {
			continue
		}
		uri := row.host.uri(s.User, row.name)
		if row.route != nil {
			uri = taggedLink(uri, s.User.Credentials.XrayUUID, row.name, row.route.tag)
		}
		if uri != "" {
			if happ && render.LinkSupportsDescription(uri) {
				if s.policy == nil || row.host.Full == nil || row.host.Full.DescriptionUnavailable {
					return ErrConfigUnavailable
				}
				if d := row.host.Full.ServerDescription; d != "" {
					uri = render.LinkWithDescription(uri, d)
				}
			}
			emit(row.host, uri)
		}
	}
	return nil
}

// Relative order of the currently supported protocols in Fastify LINE_PREFERENCE.
func (h *indexedHost) lineRank() int {
	if h.Extra != nil {
		switch h.Extra.Kind {
		case "vmess", "socks", "http":
			return 0
		case "tuic":
			return 2
		case "anytls":
			return 3
		case "shadowtls":
			return 4
		default:
			return 6
		}
	}
	switch {
	case h.Shadowsocks != nil:
		return 5
	case h.Hysteria != nil:
		return 1
	default:
		return 0 // Xray
	}
}

func preferLine(candidate, current *indexedHost) bool {
	if a, b := candidate.lineRank(), current.lineRank(); a != b {
		return a < b
	}
	return candidate.Link.Port < current.Link.Port
}

func taggedLink(uri, uuid, label string, tag int) string {
	if uri == "" {
		return ""
	}
	base, _, _ := strings.Cut(uri, "#")
	return render.WithRemark(strings.Replace(base, uuid, taggedUUID(uuid, tag), 1), label)
}

func taggedUUID(uuid string, tag int) string {
	parts := strings.Split(uuid, "-")
	tagged := uuid
	if len(parts) == 5 && len(parts[2]) == 4 {
		parts[2] = fmt.Sprintf("%04x", tag)
		tagged = strings.Join(parts, "-")
	}
	return tagged
}
