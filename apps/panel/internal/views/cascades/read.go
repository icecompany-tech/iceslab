// Package cascades is a cascade's provisioning status as the admin API shows it: the
// cascade's save and its nodes from Topology, their state from Fleet and what the
// push did from Provisioning (cascade.service.ts:1622-1705). The address is the
// old one.
package cascades

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// Hop is one node the save pushed to.
type Hop struct {
	NodeID  uuid.UUID `json:"nodeId"`
	Name    string    `json:"name"`
	Applied bool      `json:"applied"`
	Online  bool      `json:"online"`
	Broken  *string   `json:"broken"`
}

// Status is whether every node took the save.
type Status struct {
	Done   bool    `json:"done"`
	Broken *string `json:"broken"`
	Hops   []Hop   `json:"hops"`
}

// CodeNotFound is the refusal of a cascade id of nothing.
const CodeNotFound = "NOT_FOUND"

type saved interface {
	SavedCascade(ctx context.Context, id uuid.UUID) (topology.Saved, bool, error)
}

type states interface {
	States(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]fleet.NodeState, error)
}

type pushes interface {
	Of(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]provisioning.NodeSync, error)
}

// View puts the contexts together.
type View struct {
	saved  saved
	states states
	pushes pushes
}

// New builds the view.
func New(s saved, st states, p pushes) *View { return &View{saved: s, states: st, pushes: p} }

// Status gives the cascade's provisioning status. Times are compared in
// milliseconds, as the old backend holds them.
func (v *View) Status(ctx context.Context, id uuid.UUID) (Status, error) {
	s, found, err := v.saved.SavedCascade(ctx, id)
	if err != nil {
		return Status{}, fmt.Errorf("cascade: %w", err)
	}
	if !found {
		return Status{}, fmt.Errorf("cascade status: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Cascade %s not found", id)))
	}
	if len(s.Nodes) == 0 {
		return Status{Hops: []Hop{}}, nil
	}
	st, err := v.states.States(ctx, s.Nodes)
	if err != nil {
		return Status{}, fmt.Errorf("node states: %w", err)
	}
	syncs, err := v.pushes.Of(ctx, s.Nodes)
	if err != nil {
		return Status{}, fmt.Errorf("push state: %w", err)
	}
	savedAt := s.At.Truncate(time.Millisecond)
	out := Status{Done: true, Hops: make([]Hop, 0, len(s.Nodes))}
	for _, id := range s.Nodes {
		n, sync := st[id], syncs[id]
		h := Hop{NodeID: id, Name: n.Name, Online: n.Status == "online", Broken: brokenReason(n.ChainStatus, sync, savedAt)}
		if sync.LastInboundSyncAt != nil {
			h.Applied = sync.LastInboundSyncAt.Truncate(time.Millisecond).After(savedAt)
		}
		out.Hops = append(out.Hops, h)
		out.Done = out.Done && h.Applied && h.Broken == nil
		if out.Broken == nil && h.Broken != nil {
			b := n.Name + ": " + *h.Broken
			out.Broken = &b
		}
	}
	return out, nil
}

// brokenReason is hopBrokenReason (cascade.service.ts:1724-1738): the chain the node
// reports down, or a push refused after the save and not followed by a success.
func brokenReason(chainStatus []byte, sync provisioning.NodeSync, savedAt time.Time) *string {
	var chain map[string]any
	if json.Unmarshal(chainStatus, &chain) == nil && chain != nil && chain["running"] == false {
		reason, _ := chain["error"].(string)
		if reason == "" {
			reason = "no reason given"
		}
		s := "chain process not running: " + reason
		return &s
	}
	var e struct {
		At      any `json:"at"`
		Message any `json:"message"`
	}
	if json.Unmarshal(sync.LastError, &e) != nil {
		return nil
	}
	at, _ := e.At.(string)
	msg, _ := e.Message.(string)
	if at == "" || msg == "" {
		return nil
	}
	when, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil
	}
	var okMillis int64
	if sync.LastInboundSyncAt != nil {
		okMillis = sync.LastInboundSyncAt.UnixMilli()
	}
	if when.UnixMilli() >= savedAt.UnixMilli() && when.UnixMilli() > okMillis {
		return &msg
	}
	return nil
}
