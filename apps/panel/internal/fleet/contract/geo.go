package contract

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
)

// Resolver is a live node's resolver servers' lists, as the node is set.
type Resolver struct {
	NodeID  uuid.UUID
	Name    string
	Servers []ResolverServer
}

// ResolverServer is one server of a node's resolver.
type ResolverServer struct {
	Domains   []string `json:"domains"`
	ExpectIPs []string `json:"expectIps"`
}

// GeoFile is a file a node said lies on its disk.
type GeoFile struct {
	Name   string `json:"name"`
	Sha256 string `json:"sha256"`
}

// GeoFact is what a node said about its geo files; nil when it has not said.
type GeoFact struct {
	Files []GeoFile `json:"files"`
}

// Resolvers gives every live node's resolver; "no resolver" is SQL NULL or JSON null.
func (n *Nodes) Resolvers(ctx context.Context) ([]Resolver, error) {
	rows, err := n.store.resolvers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Resolver, 0, len(rows))
	for _, r := range rows {
		var dns struct {
			Servers []ResolverServer `json:"servers"`
		}
		_ = json.Unmarshal(r.dns, &dns) // a value that does not parse holds no server
		out = append(out, Resolver{NodeID: r.id, Name: r.name, Servers: dns.Servers})
	}
	return out, nil
}

// GeoFacts gives what each asked node said about its geo files.
func (n *Nodes) GeoFacts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*GeoFact, error) {
	raw, err := n.store.geoFacts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]*GeoFact, len(raw))
	for id, v := range raw {
		var f *GeoFact
		_ = json.Unmarshal(v, &f) // null, or a value that does not parse, is no report
		out[id] = f
	}
	return out, nil
}
