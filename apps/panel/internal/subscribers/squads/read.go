// Package squads holds the squads: which profiles and hosts their members are
// served, which exits of a cascade they may take and which policies they get.
package squads

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// ExitEntry is one cascade in a squad's exit list. Absent cascade: every exit. Both
// lists empty: the cascade is off for this squad.
type ExitEntry struct {
	CascadeID    uuid.UUID   `json:"cascadeId"`
	DirectionIDs []uuid.UUID `json:"directionIds"`
	// ExitNodeIDs is for the screen that has not moved to directions yet: the current
	// pool of each allowed direction and the node of a legacy hop row.
	ExitNodeIDs []uuid.UUID `json:"exitNodeIds"`
}

// Squad is one squad as the admin API gives it. An empty HostIDs means all hosts of
// its profiles, not none: the list is an opt-in restriction.
type Squad struct {
	ID                    uuid.UUID   `json:"id"`
	Name                  string      `json:"name"`
	Description           *string     `json:"description"`
	ProfileIDs            []uuid.UUID `json:"profileIds"`
	HostIDs               []uuid.UUID `json:"hostIds"`
	ExitACL               []ExitEntry `json:"exitAcl"`
	PolicyIDs             []uuid.UUID `json:"policyIds"`
	RoutingPreset         *string     `json:"routingPreset"`
	CustomRoutingPresetID *uuid.UUID  `json:"customRoutingPresetId"`
	HwidDeviceLimit       *int32      `json:"hwidDeviceLimit"`
	MemberCount           int64       `json:"memberCount"`
	CreatedAt             string      `json:"createdAt"`
	UpdatedAt             string      `json:"updatedAt"`
}

// Row is a stored squad.
type Row struct {
	ID                    uuid.UUID
	Name                  string
	Description           *string
	RoutingPreset         *string
	CustomRoutingPresetID *uuid.UUID
	HwidDeviceLimit       *int32
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// ExitRow is one row of the exit list: a direction, or on a cascade stored as hops
// only, an exit node.
type ExitRow struct {
	CascadeID   uuid.UUID
	DirectionID *uuid.UUID
	ExitNodeID  *uuid.UUID
}

// Relations are a squad's rows in the join tables.
type Relations struct {
	Profiles, Hosts, Policies []uuid.UUID
	Exits                     []ExitRow
	Off                       []uuid.UUID
	Members                   int64
}

// CodeNotFound is the refusal of an id of nothing.
const CodeNotFound = "NOT_FOUND"

// ErrNoRow is the store's word for an id of nothing.
var ErrNoRow = errors.New("no such squad")

type reader interface {
	Squads(ctx context.Context) ([]Row, error)
	SquadByID(ctx context.Context, id uuid.UUID) (Row, error)
	Relations(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Relations, error)
}

// pools is what a squad asks Topology, a level below: the current pool of each
// direction its exit list names (topology/contract).
type pools interface {
	DirectionPools(ctx context.Context, directionIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error)
}

// Service answers the module's questions.
type Service struct {
	store reader
	pools pools
}

// New builds the service over its store and Topology's pools.
func New(store reader, p pools) *Service { return &Service{store: store, pools: p} }

// List gives every squad in the display order saved by the panel.
func (s *Service) List(ctx context.Context) ([]Squad, error) {
	rows, err := s.store.Squads(ctx)
	if err != nil {
		return nil, fmt.Errorf("squads: %w", err)
	}
	if len(rows) == 0 {
		return []Squad{}, nil
	}
	return s.assemble(ctx, rows)
}

// Get gives one squad.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Squad, error) {
	row, err := s.store.SquadByID(ctx, id)
	if errors.Is(err, ErrNoRow) {
		return Squad{}, notFound(id)
	}
	if err != nil {
		return Squad{}, fmt.Errorf("squad: %w", err)
	}
	out, err := s.assemble(ctx, []Row{row})
	if err != nil {
		return Squad{}, err
	}
	return out[0], nil
}

func (s *Service) assemble(ctx context.Context, rows []Row) ([]Squad, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	relations, err := s.store.Relations(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("squad relations: %w", err)
	}
	var directions []uuid.UUID
	for _, rel := range relations {
		for _, e := range rel.Exits {
			if e.DirectionID != nil {
				directions = append(directions, *e.DirectionID)
			}
		}
	}
	pool, err := s.pools.DirectionPools(ctx, directions)
	if err != nil {
		return nil, fmt.Errorf("direction pools: %w", err)
	}
	out := make([]Squad, 0, len(rows))
	for _, r := range rows {
		rel := relations[r.ID]
		out = append(out, Squad{
			ID:                    r.ID,
			Name:                  r.Name,
			Description:           r.Description,
			ProfileIDs:            orEmpty(rel.Profiles),
			HostIDs:               orEmpty(rel.Hosts),
			ExitACL:               exitACL(rel.Exits, rel.Off, pool),
			PolicyIDs:             orEmpty(rel.Policies),
			RoutingPreset:         r.RoutingPreset,
			CustomRoutingPresetID: r.CustomRoutingPresetID,
			HwidDeviceLimit:       r.HwidDeviceLimit,
			MemberCount:           rel.Members,
			CreatedAt:             httpjson.ISO(r.CreatedAt),
			UpdatedAt:             httpjson.ISO(r.UpdatedAt),
		})
	}
	return out, nil
}

// exitACL makes one entry per cascade, and an empty one for each cascade switched
// off. A row with neither key (a deleted direction) still makes the entry exist:
// restricted to nothing, as the subscription reads it. Rows come in key order, so
// the answer does too. Written together, so a cascade cannot be in both; were it
// ever, off wins here as in the subscription: less access.
func exitACL(rows []ExitRow, off []uuid.UUID, pool map[uuid.UUID][]uuid.UUID) []ExitEntry {
	out := []ExitEntry{}
	at := map[uuid.UUID]int{}
	entry := func(cascade uuid.UUID) *ExitEntry {
		i, ok := at[cascade]
		if !ok {
			i = len(out)
			at[cascade] = i
			out = append(out, ExitEntry{CascadeID: cascade, DirectionIDs: []uuid.UUID{}, ExitNodeIDs: []uuid.UUID{}})
		}
		return &out[i]
	}
	for _, r := range rows {
		e := entry(r.CascadeID)
		e.DirectionIDs = addOnce(e.DirectionIDs, r.DirectionID)
		if r.DirectionID != nil {
			for _, n := range pool[*r.DirectionID] {
				e.ExitNodeIDs = addOnce(e.ExitNodeIDs, &n)
			}
		}
		e.ExitNodeIDs = addOnce(e.ExitNodeIDs, r.ExitNodeID)
	}
	for _, cascade := range off {
		e := entry(cascade)
		e.DirectionIDs, e.ExitNodeIDs = []uuid.UUID{}, []uuid.UUID{}
	}
	return out
}

func addOnce(list []uuid.UUID, id *uuid.UUID) []uuid.UUID {
	if id == nil {
		return list
	}
	for _, have := range list {
		if have == *id {
			return list
		}
	}
	return append(list, *id)
}

func orEmpty(v []uuid.UUID) []uuid.UUID {
	if v == nil {
		return []uuid.UUID{}
	}
	return v
}
