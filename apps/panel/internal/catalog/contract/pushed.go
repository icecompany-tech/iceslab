package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract/sqlcgen"
)

// DefaultAWGSubnet is Fastify's allocator fallback when a profile omits its subnet.
const DefaultAWGSubnet = "10.66.66.0/24"

// PushedBinding is a binding a push sends to its node: enabled, of an enabled
// profile (pushed-bindings.ts).
type PushedBinding struct {
	ID          uuid.UUID
	Port        int32
	ProfileID   uuid.UUID
	ProfileName string
	Protocol    string
	Engine      *string
	AwgProtocol *int16
	// Config and Overrides as stored; the push merges them, the overrides win.
	Config, Overrides []byte
}

// Pushed answers what a node is sent and what its cores serve.
type Pushed struct{ store *store }

// Bindings gives a node's pushed bindings by port, then id.
func (p *Pushed) Bindings(ctx context.Context, node uuid.UUID) ([]PushedBinding, error) {
	return p.store.pushedBindings(ctx, node)
}

// HostsByEngine counts, per asked node, the enabled hosts of enabled bindings by
// core row, "protocol|effective engine" (node-core-gate.ts:362-378).
func (p *Pushed) HostsByEngine(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]map[string]int, error) {
	return p.store.hostsByEngine(ctx, nodes)
}

// ServedBinding is an enabled binding of an enabled profile on a node, with its
// enabled hosts: what a squad can reach there (user-reach.ts:84-98).
type ServedBinding struct {
	ID, NodeID, ProfileID uuid.UUID
	Protocol              string
	Port                  int32
	AwgProtocol           *int16
	// The allocator reads the profile. The agent and subscription use the
	// binding override, including an explicit null which disables the subnet.
	AWGProfileSubnet, AWGEffectiveSubnet string
	HostIDs                              []uuid.UUID
}

// ServedOn gives enabled bindings, including those with no enabled hosts,
// in the order the agent receives them (port, then ID) on each node.
func (p *Pushed) ServedOn(ctx context.Context, nodes []uuid.UUID) ([]ServedBinding, error) {
	rows, err := p.store.queries.ServedBindingsOn(ctx, sqlcgen.ServedBindingsOnParams{NodeIds: nodes, AwgDefaultSubnet: DefaultAWGSubnet})
	if err != nil {
		return nil, fmt.Errorf("served bindings: %w", err)
	}
	out := make([]ServedBinding, 0, len(rows))
	for _, r := range rows {
		out = append(out, ServedBinding{
			ID: r.ID, NodeID: r.NodeID, ProfileID: r.ProfileID, Protocol: r.Protocol, Port: r.Port,
			AwgProtocol: r.AwgProtocol, AWGProfileSubnet: r.AwgProfileSubnet, AWGEffectiveSubnet: r.AwgEffectiveSubnet,
			HostIDs: r.HostIds,
		})
	}
	return out, nil
}
