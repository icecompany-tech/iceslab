package mirror

import (
	"math"
	"slices"
	"sort"
	"unicode/utf16"
)

// topNDirectHosts chooses distinct nodes in catalog order, preferring an exact
// match of the configured region. Fastify passes unknown load for every node,
// so ties keep the binding order. Hosts on the retained nodes keep that order.
func topNDirectHosts(hosts []*indexedHost, limit int, country string) []*indexedHost {
	if limit <= 0 || limit >= len(hosts) {
		return hosts
	}
	type rankedNode struct {
		id      string
		matches bool
	}
	seen := make(map[string]bool)
	var ranked []rankedNode
	for _, h := range hosts {
		if !seen[h.NodeID] {
			seen[h.NodeID] = true
			ranked = append(ranked, rankedNode{h.NodeID, country != "" && h.RegionCode == country})
		}
	}
	if limit >= len(ranked) {
		return hosts
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].matches && !ranked[j].matches })
	keep := make(map[string]bool, limit)
	for _, n := range ranked[:limit] {
		keep[n.id] = true
	}
	return slices.DeleteFunc(hosts, func(h *indexedHost) bool { return !keep[h.NodeID] })
}

// orderDirectHosts applies rendezvous to the selected, catalog-ordered hosts.
// Profiles appear in first eligible binding order. Hosts of one node keep
// their relative order and use a single entry pool slot.
func orderDirectHosts(hosts []*indexedHost, userID string, limit int) []*indexedHost {
	var profiles []string
	byProfile := make(map[string][]*indexedHost)
	for _, h := range hosts {
		if _, seen := byProfile[h.ProfileID]; !seen {
			profiles = append(profiles, h.ProfileID)
		}
		byProfile[h.ProfileID] = append(byProfile[h.ProfileID], h)
	}

	ordered := make([]*indexedHost, 0, len(hosts))
	for _, profile := range profiles {
		type node struct {
			id    string
			score float64
		}
		var nodes []node
		byNode := make(map[string][]*indexedHost)
		for _, h := range byProfile[profile] {
			if _, seen := byNode[h.NodeID]; !seen {
				nodes = append(nodes, node{h.NodeID, rendezvousScore(userID, h.NodeID, h.Weight)})
			}
			byNode[h.NodeID] = append(byNode[h.NodeID], h)
		}
		sort.Slice(nodes, func(i, j int) bool {
			if nodes[i].score == nodes[j].score {
				return nodes[i].id < nodes[j].id
			}
			return nodes[i].score > nodes[j].score
		})
		if limit > 0 && limit < len(nodes) {
			nodes = nodes[:limit]
		}
		for _, node := range nodes {
			ordered = append(ordered, byNode[node.id]...)
		}
	}
	return ordered
}

func rendezvousScore(userID, nodeID string, weight int) float64 {
	// Fastify hashes JS charCodeAt units, including surrogate pairs in entry labels.
	key := userID + ":" + nodeID
	hash := uint32(0x811c9dc5)
	for _, r := range key {
		if r > 0xffff {
			hi, lo := utf16.EncodeRune(r)
			hash = (hash ^ uint32(hi)) * 0x01000193
			r = lo
		}
		hash = (hash ^ uint32(r)) * 0x01000193
	}
	unit := (float64(hash) + 0.5) / 4294967296
	return -float64(max(weight, 1)) / math.Log(unit)
}
