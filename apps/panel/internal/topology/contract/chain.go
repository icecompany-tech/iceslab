package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// ChainPosition is one step of a cascade with its pool, nodes by id.
type ChainPosition struct {
	Position      int32
	EntryProtocol *string
	LinkParams    []byte
	NodeIDs       []uuid.UUID
}

// ChainDirection is one way out: a pool, or a named outbound in its place.
type ChainDirection struct {
	ID         uuid.UUID
	Tag        int32
	LinkParams []byte
	OutboundID *uuid.UUID
	NodeIDs    []uuid.UUID
}

// ChainLink is one leg as stored: its credential is the config.
type ChainLink struct {
	FromNodeID, ToNodeID uuid.UUID
	DirectionTag         int32
	Config               []byte
}

// ChainTunnel is one AWG tunnel under a pair's legs, its credential as stored.
type ChainTunnel struct {
	FromNodeID, ToNodeID uuid.UUID
	Index, Port          int32
	Config               []byte
}

// ChainTopology is the cascade a node's chain is drawn from, read whole: the oldest
// enabled cascade, not dead (A-223), whose legs touch the node or whose position
// holds it with a named outbound to dial (cascade.service.ts:3261-3335). Every list
// in an order of its own full key.
type ChainTopology struct {
	CascadeID     uuid.UUID
	AutoProfile   bool
	EntryPolicyID *uuid.UUID
	Positions     []ChainPosition
	Directions    []ChainDirection
	Links         []ChainLink
	Tunnels       []ChainTunnel
}

// ChainTopologyOf gives the cascade of a node's chain; nil when it is in none.
func (r *Reader) ChainTopologyOf(ctx context.Context, node uuid.UUID) (*ChainTopology, error) {
	members, err := r.store.enabledMembers(ctx)
	if err != nil {
		return nil, err
	}
	dead := []uuid.UUID{}
	for id := range deadOf(members) {
		dead = append(dead, id)
	}
	return r.store.chainTopology(ctx, node, dead)
}

// PolicyRule is an enabled rule of a node policy as stored.
type PolicyRule struct {
	ID            uuid.UUID
	MatchDomain   []string
	MatchIP       []string
	MatchPort     *string
	MatchProtocol []string
	MatchNetwork  *string
	ActionKind    string
	// The direction a cascade rule goes out through, nil when the rule names none.
	DirectionTag       *int32
	DirectionCascadeID *uuid.UUID
}

// NodePolicyRules gives the enabled rules of a node's policy by position, and
// whether the node runs a policy at all: one with no enabled rule is still sent.
func (r *Reader) NodePolicyRules(ctx context.Context, node uuid.UUID) ([]PolicyRule, bool, error) {
	policies, err := r.store.policiesOf(ctx, []uuid.UUID{node})
	if err != nil {
		return nil, false, err
	}
	policy := policies[node]
	if policy == nil {
		return nil, false, nil
	}
	rules, err := r.store.enabledRules(ctx, *policy)
	return rules, err == nil, err
}

// EnabledRulesOf gives the enabled rules of a node's policy by position; none when
// the node runs no policy.
func (r *Reader) EnabledRulesOf(ctx context.Context, node uuid.UUID) ([]PolicyRule, error) {
	policies, err := r.store.policiesOf(ctx, []uuid.UUID{node})
	if err != nil {
		return nil, err
	}
	policy := policies[node]
	if policy == nil {
		return nil, nil
	}
	return r.store.enabledRules(ctx, *policy)
}

// CascadeRule is a rule of a node policy that goes out through a cascade, enabled
// or not, with the tag of its direction (nil when it names none).
type CascadeRule struct {
	ID           uuid.UUID
	DirectionTag *int32
}

// CascadeRulesOf gives the cascade rules of a node's policy; none when the node runs
// no policy.
func (r *Reader) CascadeRulesOf(ctx context.Context, node uuid.UUID) ([]CascadeRule, error) {
	policies, err := r.store.policiesOf(ctx, []uuid.UUID{node})
	if err != nil {
		return nil, err
	}
	policy := policies[node]
	if policy == nil {
		return nil, nil
	}
	rows, err := r.store.queries.CascadeRulesOfPolicy(ctx, *policy)
	if err != nil {
		return nil, fmt.Errorf("cascade rules: %w", err)
	}
	out := make([]CascadeRule, 0, len(rows))
	for _, x := range rows {
		out = append(out, CascadeRule{ID: x.ID, DirectionTag: x.DirectionTag})
	}
	return out, nil
}
