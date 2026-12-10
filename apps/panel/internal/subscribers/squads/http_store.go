package squads

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads/sqlcgen"
)

// DBStore reads the module's tables.
type DBStore struct{ queries *sqlcgen.Queries }

// Squads reads the table in display order.
func (s *DBStore) Squads(ctx context.Context) ([]Row, error) {
	rows, err := s.queries.Squads(ctx)
	if err != nil {
		return nil, fmt.Errorf("squads: %w", err)
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, Row(r))
	}
	return out, nil
}

// SquadByID reads one row, ErrNotFound when there is none.
func (s *DBStore) SquadByID(ctx context.Context, id uuid.UUID) (Row, error) {
	r, err := s.queries.SquadByID(ctx, id)
	if noSquadRow(err) {
		return Row{}, ErrNoRow
	}
	if err != nil {
		return Row{}, fmt.Errorf("squad by id: %w", err)
	}
	return Row(r), nil
}

// Relations reads the join tables of these squads, every list in key order.
func (s *DBStore) Relations(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Relations, error) {
	out := make(map[uuid.UUID]Relations, len(ids))
	edit := func(id uuid.UUID, f func(*Relations)) {
		r := out[id]
		f(&r)
		out[id] = r
	}
	profiles, err := s.queries.Profiles(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("profiles: %w", err)
	}
	for _, r := range profiles {
		edit(r.GroupID, func(x *Relations) { x.Profiles = append(x.Profiles, r.ProfileID) })
	}
	hosts, err := s.queries.Hosts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("hosts: %w", err)
	}
	for _, r := range hosts {
		edit(r.GroupID, func(x *Relations) { x.Hosts = append(x.Hosts, r.HostID) })
	}
	policies, err := s.queries.Policies(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("policies: %w", err)
	}
	for _, r := range policies {
		edit(r.GroupID, func(x *Relations) { x.Policies = append(x.Policies, r.PolicyID) })
	}
	exits, err := s.queries.Exits(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("exits: %w", err)
	}
	for _, r := range exits {
		edit(r.GroupID, func(x *Relations) {
			x.Exits = append(x.Exits, ExitRow{CascadeID: r.CascadeID, DirectionID: r.DirectionID, ExitNodeID: r.ExitNodeID})
		})
	}
	off, err := s.queries.CascadesOff(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("cascades off: %w", err)
	}
	for _, r := range off {
		edit(r.GroupID, func(x *Relations) { x.Off = append(x.Off, r.CascadeID) })
	}
	members, err := s.queries.MemberCounts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("member counts: %w", err)
	}
	for _, r := range members {
		edit(r.GroupID, func(x *Relations) { x.Members = r.Members })
	}
	return out, nil
}
