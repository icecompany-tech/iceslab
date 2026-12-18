// Package cascades holds the cascades: a path from an entry through transits to the
// directions out, each a pool of nodes, the legs between them and the tunnels under
// the legs. Here the reads; the writes come with slice 3.
package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

// Fields are the keys of the answer a screen cannot take for granted, named by the
// server that renders them (cascade.mapper.ts:121-131); the list carries them.
func Fields() []string {
	return []string{
		"autoProfile",
		"entryPolicy",
		"nextDirectionTag",
		"tunnels",
		"positions[].linkParams",
		"directions[].linkProtocol",
		"directions[].linkParams",
		"directions[].linkPort",
		"directions[].outboundId",
	}
}

// LegParams is what the operator chose about a leg beyond its cell. A key this build
// does not know reads as absent (direction-merge.ts:36).
type LegParams struct {
	Congestion *string `json:"congestion,omitempty"`
	Underlay   *string `json:"underlay,omitempty"`
	GREMTU     *int    `json:"greMtu,omitempty"`
}

// Hop is a node of a cascade stored before positions and directions.
type Hop struct {
	ID            uuid.UUID `json:"id"`
	NodeID        uuid.UUID `json:"nodeId"`
	NodeName      string    `json:"nodeName"`
	Position      int32     `json:"position"`
	EntryProtocol *string   `json:"entryProtocol"`
	LinkProtocol  *string   `json:"linkProtocol"`
}

// Position is one step of the path, a pool of interchangeable nodes.
type Position struct {
	Position      int32       `json:"position"`
	NodeIDs       []uuid.UUID `json:"nodeIds"`
	EntryProtocol *string     `json:"entryProtocol"`
	LinkProtocol  *string     `json:"linkProtocol"`
	LinkParams    *LegParams  `json:"linkParams"`
}

// Direction is a way out, with its frozen tag. NodeIDs is empty when it stands on a
// named outbound.
type Direction struct {
	ID           uuid.UUID   `json:"id"`
	Tag          int32       `json:"tag"`
	CountryCode  *string     `json:"countryCode"`
	NodeIDs      []uuid.UUID `json:"nodeIds"`
	OutboundID   *uuid.UUID  `json:"outboundId"`
	LinkProtocol *string     `json:"linkProtocol"`
	LinkParams   *LegParams  `json:"linkParams"`
	LinkPort     *int32      `json:"linkPort"`
}

// Tunnel is one AmneziaWG tunnel under a leg, with no key in it.
type Tunnel struct {
	FromNodeID  uuid.UUID `json:"fromNodeId"`
	ToNodeID    uuid.UUID `json:"toNodeId"`
	Iface       string    `json:"iface"`
	Network     string    `json:"network"`
	FromAddress string    `json:"fromAddress"`
	ToAddress   string    `json:"toAddress"`
	Port        int32     `json:"port"`
	// PublicLinkPortOpen is false only when every leg into the receiving node rides a
	// tunnel: its link-in then listens on the inner addresses alone.
	PublicLinkPortOpen bool `json:"publicLinkPortOpen"`
}

// EntryPolicy is the route policy of the entry's users who cannot pick one.
type EntryPolicy struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Ordinal int32     `json:"ordinal"`
}

// Cascade is one cascade as the admin API gives it.
type Cascade struct {
	ID               uuid.UUID    `json:"id"`
	Name             string       `json:"name"`
	Enabled          bool         `json:"enabled"`
	Mode             string       `json:"mode"`
	HideHopsFromSub  bool         `json:"hideHopsFromSub"`
	AutoProfile      bool         `json:"autoProfile"`
	EntryPolicy      *EntryPolicy `json:"entryPolicy"`
	Hops             []Hop        `json:"hops"`
	Positions        []Position   `json:"positions"`
	Directions       []Direction  `json:"directions"`
	NextDirectionTag int32        `json:"nextDirectionTag"`
	Tunnels          []Tunnel     `json:"tunnels"`
	CreatedAt        string       `json:"createdAt"`
	UpdatedAt        string       `json:"updatedAt"`
}

// Row is a stored cascade.
type Row struct {
	ID               uuid.UUID
	Name             string
	Enabled          bool
	Mode             string
	HideHopsFromSub  bool
	AutoProfile      bool
	EntryPolicyID    *uuid.UUID
	NextDirectionTag int32
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Parts are a cascade's rows in its other tables. LinkParams lie as the column holds them.
type Parts struct {
	Hops       []Hop
	Positions  []StoredPosition
	Directions []StoredDirection
	Tunnels    []StoredTunnel
	Links      []StoredLink
}

// StoredPosition is a position row with its pool.
type StoredPosition struct {
	Position      int32
	NodeIDs       []uuid.UUID
	EntryProtocol *string
	LinkProtocol  *string
	LinkParams    []byte
}

// StoredDirection is a direction row with its pool.
type StoredDirection struct {
	ID           uuid.UUID
	Tag          int32
	CountryCode  *string
	NodeIDs      []uuid.UUID
	OutboundID   *uuid.UUID
	LinkProtocol *string
	LinkParams   []byte
	LinkPort     *int32
}

// StoredTunnel is a tunnel row without its key.
type StoredTunnel struct {
	FromNodeID, ToNodeID uuid.UUID
	Index, Port          int32
}

// StoredLink is a leg: who dials whom for which direction.
type StoredLink struct {
	FromNodeID, ToNodeID uuid.UUID
	DirectionTag         int32
}

// CodeNotFound is the refusal of an id of nothing.
const CodeNotFound = "NOT_FOUND"

// ErrNoRow is the store's word for an id of nothing.
var ErrNoRow = errors.New("no such cascade")

type reader interface {
	Cascades(ctx context.Context) ([]Row, error)
	CascadeByID(ctx context.Context, id uuid.UUID) (Row, error)
	Parts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Parts, error)
}

// nodeNames is Fleet's, a level below.
type nodeNames interface {
	Names(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
}

// routePolicies is Routing's, a level below.
type routePolicies interface {
	List(ctx context.Context) ([]routing.RoutePolicy, error)
}

// Service answers the module's questions.
type Service struct {
	store    reader
	nodes    nodeNames
	policies routePolicies
}

// New builds the service over its store, Fleet's names and Routing's policies.
func New(store reader, nodes nodeNames, policies routePolicies) *Service {
	return &Service{store: store, nodes: nodes, policies: policies}
}

// List gives every cascade in the ownership order, oldest first (A-101).
func (s *Service) List(ctx context.Context) ([]Cascade, error) {
	rows, err := s.store.Cascades(ctx)
	if err != nil {
		return nil, fmt.Errorf("cascades: %w", err)
	}
	return s.assemble(ctx, rows)
}

// Get gives one cascade.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Cascade, error) {
	row, err := s.store.CascadeByID(ctx, id)
	if errors.Is(err, ErrNoRow) {
		return Cascade{}, fmt.Errorf("cascade not found: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Cascade %s not found", id)))
	}
	if err != nil {
		return Cascade{}, fmt.Errorf("cascade: %w", err)
	}
	out, err := s.assemble(ctx, []Row{row})
	if err != nil {
		return Cascade{}, err
	}
	return out[0], nil
}

func (s *Service) assemble(ctx context.Context, rows []Row) ([]Cascade, error) {
	if len(rows) == 0 {
		return []Cascade{}, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	parts, err := s.store.Parts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("cascade parts: %w", err)
	}
	var hopNodes []uuid.UUID
	for _, p := range parts {
		for _, h := range p.Hops {
			hopNodes = append(hopNodes, h.NodeID)
		}
	}
	names, err := s.nodes.Names(ctx, hopNodes)
	if err != nil {
		return nil, fmt.Errorf("hop names: %w", err)
	}
	policies, err := s.policies.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("entry policies: %w", err)
	}
	out := make([]Cascade, 0, len(rows))
	for _, r := range rows {
		out = append(out, toCascade(r, parts[r.ID], names, policies))
	}
	return out, nil
}

func toCascade(r Row, p Parts, names map[uuid.UUID]string, policies []routing.RoutePolicy) Cascade {
	hops := make([]Hop, 0, len(p.Hops))
	for _, h := range p.Hops {
		h.NodeName = names[h.NodeID]
		hops = append(hops, h)
	}
	positions := make([]Position, 0, len(p.Positions))
	for _, x := range p.Positions {
		positions = append(positions, Position{Position: x.Position, NodeIDs: orEmpty(x.NodeIDs), EntryProtocol: x.EntryProtocol, LinkProtocol: x.LinkProtocol, LinkParams: legParams(x.LinkParams)})
	}
	directions := make([]Direction, 0, len(p.Directions))
	for _, d := range p.Directions {
		directions = append(directions, Direction{ID: d.ID, Tag: d.Tag, CountryCode: d.CountryCode, NodeIDs: orEmpty(d.NodeIDs), OutboundID: d.OutboundID, LinkProtocol: d.LinkProtocol, LinkParams: legParams(d.LinkParams), LinkPort: d.LinkPort})
	}
	var entry *EntryPolicy
	if r.EntryPolicyID != nil {
		for _, pol := range policies {
			if pol.ID == *r.EntryPolicyID {
				entry = &EntryPolicy{ID: pol.ID, Name: pol.Name, Ordinal: pol.Ordinal}
			}
		}
	}
	return Cascade{
		ID:               r.ID,
		Name:             r.Name,
		Enabled:          r.Enabled,
		Mode:             r.Mode,
		HideHopsFromSub:  r.HideHopsFromSub,
		AutoProfile:      r.AutoProfile,
		EntryPolicy:      entry,
		Hops:             hops,
		Positions:        positions,
		Directions:       directions,
		NextDirectionTag: r.NextDirectionTag,
		Tunnels:          tunnelsOf(positions, directions, p.Tunnels, p.Links),
		CreatedAt:        httpjson.ISO(r.CreatedAt),
		UpdatedAt:        httpjson.ISO(r.UpdatedAt),
	}
}

// legParams is the one reader of the column (direction-merge.ts:36): anything not an
// object, and any value this build does not know, reads as absent.
func legParams(raw []byte) *LegParams {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return nil
	}
	out := LegParams{}
	if c, ok := v["congestion"].(string); ok && slices.Contains([]string{"bbr", "cubic", "new_reno"}, c) {
		out.Congestion = &c
	}
	if u, ok := v["underlay"].(string); ok && slices.Contains(input.Underlays(), u) {
		out.Underlay = &u
		if mtu, ok := v["greMtu"].(float64); u == "gre" && ok && mtu >= input.MinGREMTU && mtu <= input.MaxGREMTU && mtu == float64(int(mtu)) {
			out.GREMTU = new(int(mtu))
		}
	}
	if out.Congestion == nil && out.Underlay == nil {
		return nil
	}
	return &out
}

func orEmpty(v []uuid.UUID) []uuid.UUID {
	if v == nil {
		return []uuid.UUID{}
	}
	return v
}
