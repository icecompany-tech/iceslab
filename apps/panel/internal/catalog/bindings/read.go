// Package bindings holds the bindings: a profile on a node, an inbound on a port.
// Here the reads; the writes come with slice 3.
package bindings

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// Binding is one binding as the admin API gives it. RendersProfile is absent when the
// node never said which engines it runs: that is not false.
type Binding struct {
	ID             uuid.UUID `json:"id"`
	ProfileID      uuid.UUID `json:"profileId"`
	NodeID         uuid.UUID `json:"nodeId"`
	Port           int32     `json:"port"`
	Transport      string    `json:"transport"`
	PublicHost     *string   `json:"publicHost"`
	PublicPort     *int32    `json:"publicPort"`
	Overrides      any       `json:"overrides"`
	Enabled        bool      `json:"enabled"`
	RendersProfile *bool     `json:"rendersProfile,omitempty"`
	CreatedAt      string    `json:"createdAt"`
	UpdatedAt      string    `json:"updatedAt"`
}

// Row is a stored binding with its profile's protocol and engine.
type Row struct {
	ID, ProfileID, NodeID uuid.UUID
	Port                  int32
	Transport             string
	PublicHost            *string
	PublicPort            *int32
	Overrides             any
	Enabled               bool
	CreatedAt, UpdatedAt  time.Time
	Protocol              string
	Engine                *string
}

// CodeNotFound is the refusal of an id of nothing.
const CodeNotFound = "NOT_FOUND"

// ErrNoRow is the store's word for an id of nothing.
var ErrNoRow = errors.New("no such binding")

type reader interface {
	Bindings(ctx context.Context, nodeID, profileID *uuid.UUID) ([]Row, error)
	BindingByID(ctx context.Context, id uuid.UUID) (Row, error)
	PortsOnNode(ctx context.Context, nodeID uuid.UUID) ([]int32, error)
}

// nodeFacts is Fleet's, a level below.
type nodeFacts interface {
	Facts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]fleet.Facts, error)
}

// Service answers the module's questions.
type Service struct {
	store reader
	nodes nodeFacts
}

// New builds the service over its store and Fleet's facts.
func New(store reader, nodes nodeFacts) *Service { return &Service{store: store, nodes: nodes} }

// List gives the bindings by node and port, without those of deleted nodes.
func (s *Service) List(ctx context.Context, nodeID, profileID *uuid.UUID) ([]Binding, error) {
	rows, err := s.store.Bindings(ctx, nodeID, profileID)
	if err != nil {
		return nil, fmt.Errorf("bindings: %w", err)
	}
	facts, err := s.facts(ctx, rows)
	if err != nil {
		return nil, err
	}
	out := make([]Binding, 0, len(rows))
	for _, r := range rows {
		if f, ok := facts[r.NodeID]; !ok || f.Deleted {
			continue
		}
		out = append(out, toBinding(r, facts[r.NodeID]))
	}
	return out, nil
}

// Get gives one binding, a deleted node's too.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Binding, error) {
	row, err := s.store.BindingByID(ctx, id)
	if errors.Is(err, ErrNoRow) {
		return Binding{}, fmt.Errorf("binding not found: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Binding %s not found", id)))
	}
	if err != nil {
		return Binding{}, fmt.Errorf("binding: %w", err)
	}
	facts, err := s.facts(ctx, []Row{row})
	if err != nil {
		return Binding{}, err
	}
	return toBinding(row, facts[row.NodeID]), nil
}

// NextFreePort suggests a listen port for a new binding on the node: the first of the
// usual ports not taken, else the first free from 20000 (profiles.service.ts:256-283).
func (s *Service) NextFreePort(ctx context.Context, nodeID uuid.UUID) (int32, error) {
	used, err := s.store.PortsOnNode(ctx, nodeID)
	if err != nil {
		return 0, fmt.Errorf("ports on node: %w", err)
	}
	taken := make(map[int32]bool, len(used))
	for _, port := range used {
		taken[port] = true
	}
	for _, p := range []int32{443, 8443, 2053, 2083, 2087, 2096} {
		if !taken[p] {
			return p, nil
		}
	}
	for p := int32(20000); p <= 65000; p++ {
		if !taken[p] {
			return p, nil
		}
	}
	return 443, nil
}

func (s *Service) facts(ctx context.Context, rows []Row) (map[uuid.UUID]fleet.Facts, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.NodeID)
	}
	facts, err := s.nodes.Facts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("node facts: %w", err)
	}
	return facts, nil
}

func toBinding(r Row, node fleet.Facts) Binding {
	transport := "tcp"
	if r.Transport == "udp" {
		transport = "udp"
	}
	b := Binding{
		ID: r.ID, ProfileID: r.ProfileID, NodeID: r.NodeID, Port: r.Port, Transport: transport,
		PublicHost: r.PublicHost, PublicPort: r.PublicPort, Overrides: r.Overrides, Enabled: r.Enabled,
		CreatedAt: httpjson.ISO(r.CreatedAt), UpdatedAt: httpjson.ISO(r.UpdatedAt),
	}
	if node.Engines != nil {
		renders := slices.Contains(node.Engines, catalog.EffectiveEngine(r.Protocol, r.Engine))
		b.RendersProfile = &renders
	}
	return b
}
