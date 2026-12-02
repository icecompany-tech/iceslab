package mirror

import (
	"math"
	"sort"
	"unicode/utf16"
)

// orderDirectHosts mirrors generateSubscription for a pull without IP/topN.
// Profiles appear in first eligible binding order. Within each profile a node
// consumes one pool slot and keeps all of its bindings and hosts in SQL order.
func orderDirectHosts(hosts []*indexedHost, userID string, limit int) []*indexedHost {
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].ordinal < hosts[j].ordinal })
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
