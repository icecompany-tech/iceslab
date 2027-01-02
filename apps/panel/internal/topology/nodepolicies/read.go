// Package nodepolicies holds what a node does with traffic: an ordered list of rules
// a node runs, first match wins.
package nodepolicies

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// Match is what a rule looks at. An empty list means any.
type Match struct {
	Domain   []string `json:"domain"`
	IP       []string `json:"ip"`
	Port     *string  `json:"port"`
	Protocol []string `json:"protocol"`
	Network  *string  `json:"network"`
}

// Action is what a match does. DirectionID is an id and never an outbound name: the
// name exists only relative to one rendering.
type Action struct {
	Kind           string     `json:"kind"`
	DirectionID    *uuid.UUID `json:"directionId"`
	DirectionLabel *string    `json:"directionLabel,omitempty"`
}

// Shadow names the earlier rule that already takes everything a rule would.
type Shadow struct {
	ID       uuid.UUID `json:"id"`
	Position int32     `json:"position"`
}

// Rule is one rule as the admin API gives it.
type Rule struct {
	ID         uuid.UUID `json:"id"`
	Position   int32     `json:"position"`
	Enabled    bool      `json:"enabled"`
	Match      Match     `json:"match"`
	Action     Action    `json:"action"`
	ShadowedBy *Shadow   `json:"shadowedBy"`
}

// Policy is one policy as the admin API gives it.
type Policy struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Description *string   `json:"description"`
	Rules       []Rule    `json:"rules"`
	NodeCount   int64     `json:"nodeCount"`
	CreatedAt   string    `json:"createdAt"`
	UpdatedAt   string    `json:"updatedAt"`
}

// Row is a stored policy.
type Row struct {
	ID          uuid.UUID
	Name        string
	Description *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// RuleRow is a stored rule with the direction it names, when it names one.
type RuleRow struct {
	PolicyID         uuid.UUID
	Rule             Rule
	DirectionTag     *int32
	DirectionCountry *string
}

// CodeNotFound is the refusal of an id of nothing.
const CodeNotFound = "NOT_FOUND"

// ErrNoRow is the store's word for an id of nothing.
var ErrNoRow = errors.New("no such node policy")

type reader interface {
	Policies(ctx context.Context) ([]Row, error)
	PolicyByID(ctx context.Context, id uuid.UUID) (Row, error)
	Rules(ctx context.Context, policyIDs []uuid.UUID) ([]RuleRow, error)
	NodeCounts(ctx context.Context, policyIDs []uuid.UUID) (map[uuid.UUID]int64, error)
}

// Service answers the module's questions.
type Service struct{ store reader }

// New builds the service over its store.
func New(store reader) *Service { return &Service{store: store} }

// List gives every policy by name.
func (s *Service) List(ctx context.Context) ([]Policy, error) {
	rows, err := s.store.Policies(ctx)
	if err != nil {
		return nil, fmt.Errorf("node policies: %w", err)
	}
	return s.assemble(ctx, rows)
}

// Get gives one policy.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Policy, error) {
	row, err := s.store.PolicyByID(ctx, id)
	if errors.Is(err, ErrNoRow) {
		return Policy{}, fmt.Errorf("get node policy: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Node policy %s not found", id)))
	}
	if err != nil {
		return Policy{}, fmt.Errorf("node policy: %w", err)
	}
	out, err := s.assemble(ctx, []Row{row})
	if err != nil {
		return Policy{}, err
	}
	return out[0], nil
}

func (s *Service) assemble(ctx context.Context, rows []Row) ([]Policy, error) {
	if len(rows) == 0 {
		return []Policy{}, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	ruleRows, err := s.store.Rules(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("node policy rules: %w", err)
	}
	counts, err := s.store.NodeCounts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("node policy counts: %w", err)
	}
	rules := make(map[uuid.UUID][]Rule, len(rows))
	for _, r := range ruleRows {
		rule := r.Rule
		rule.Action.DirectionLabel = directionLabel(r)
		rules[r.PolicyID] = append(rules[r.PolicyID], rule)
	}
	out := make([]Policy, 0, len(rows))
	for _, r := range rows {
		list := rules[r.ID]
		if list == nil {
			list = []Rule{}
		}
		markShadowed(list)
		out = append(out, Policy{
			ID:          r.ID,
			Name:        r.Name,
			Description: r.Description,
			Rules:       list,
			NodeCount:   counts[r.ID],
			CreatedAt:   httpjson.ISO(r.CreatedAt),
			UpdatedAt:   httpjson.ISO(r.UpdatedAt),
		})
	}
	return out, nil
}

func directionLabel(r RuleRow) *string {
	if r.DirectionTag == nil {
		return nil
	}
	if r.DirectionCountry != nil {
		label := strings.ToUpper(*r.DirectionCountry)
		return &label
	}
	label := fmt.Sprintf("direction %d", *r.DirectionTag)
	return &label
}

// markShadowed marks every rule an earlier one has already swallowed. Sound, not
// complete, on purpose: it claims a rule is dead only when the earlier one is at
// least as broad on every axis. A false "this never runs" would have the operator
// delete a rule that was doing its job.
func markShadowed(rules []Rule) {
	for i := range rules {
		rules[i].ShadowedBy = nil
		if !rules[i].Enabled {
			continue
		}
		for j := range i {
			if rules[j].Enabled && covers(rules[j].Match, rules[i].Match) {
				rules[i].ShadowedBy = &Shadow{ID: rules[j].ID, Position: rules[j].Position}
				break
			}
		}
	}
}

// covers says whether a matches everything b matches.
func covers(a, b Match) bool {
	return coversList(a.Domain, b.Domain) &&
		coversList(a.IP, b.IP) &&
		coversScalar(a.Port, b.Port) &&
		coversList(a.Protocol, b.Protocol) &&
		coversNetwork(a.Network, b.Network)
}

// coversList: an empty a is any. A non-empty a covers only a non-empty b with all
// its entries inside: an empty b is the broader of the two.
func coversList(a, b []string) bool {
	if len(a) == 0 {
		return true
	}
	if len(b) == 0 {
		return false
	}
	for _, v := range b {
		if !slices.Contains(a, v) {
			return false
		}
	}
	return true
}

func coversScalar(a, b *string) bool {
	if a == nil || *a == "" {
		return true
	}
	return b != nil && *a == *b
}

// coversNetwork: tcp,udp covers each half, anything else has to match exactly.
func coversNetwork(a, b *string) bool {
	if a == nil || *a == "" {
		return true
	}
	if b == nil {
		return false
	}
	return *a == *b || (*a == "tcp,udp" && (*b == "tcp" || *b == "udp"))
}
