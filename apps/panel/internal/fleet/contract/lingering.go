package contract

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
)

// LiveNode is a node that is not deleted.
type LiveNode struct {
	ID   uuid.UUID
	Name string
}

// LingeringUser is one name xray still holds connections for after the user was
// taken off: their id, or the login of a socks or http door (A-218).
type LingeringUser struct {
	Email    string `json:"email"`
	Sessions int    `json:"sessions"`
}

// Lingering is a node's last answer about who lingers, kept three polls.
type Lingering struct {
	ObservedAt string          `json:"observedAt"`
	Users      []LingeringUser `json:"users"`
}

// Presence answers what the nodes said in their last polls (lingering.ts). A node
// whose agent did not say has no entry: not checked, never "nobody".
type Presence struct{ store *presenceStore }

// LiveNodes gives the nodes that are not deleted, in the base's order.
func (p *Presence) LiveNodes(ctx context.Context) ([]LiveNode, error) {
	return p.store.liveNodes(ctx)
}

// Lingering gives each asked node's last answer that can be read.
func (p *Presence) Lingering(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Lingering, error) {
	raw, err := p.store.lingering(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]Lingering{}
	for id, v := range raw {
		var l Lingering
		// A value nobody can read is no fact.
		if json.Unmarshal([]byte(v), &l) == nil {
			out[id] = l
		}
	}
	return out, nil
}
