package squads

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type optional[T any] struct {
	Set   bool
	Value *T
}

type writeInput struct {
	Name                      *string
	Description               optional[string]
	RoutingPreset             optional[string]
	CustomPreset              optional[uuid.UUID]
	HWID                      optional[int32]
	HWIDOverflow              bool
	Profiles, Hosts, Policies []uuid.UUID
	ACL                       []ExitEntry
}

const allSquadID = "00000000-0000-0000-0000-000000000001"

func notFound(id uuid.UUID) *kernel.Refusal {
	return kernel.Refuse(CodeNotFound, fmt.Sprintf("Squad %s not found", id))
}

func invalidExit(message string) *kernel.Refusal { return kernel.Refuse("EXIT_ACL_INVALID", message) }

func nameTaken(name string) *kernel.Refusal {
	return kernel.Refuse("NAME_TAKEN", fmt.Sprintf("Squad %q already exists", name))
}

func missingPreset(id uuid.UUID) *kernel.Refusal {
	r := kernel.Refuse("ROUTING_PRESET_NOT_FOUND", fmt.Sprintf("Routing preset %s does not exist", id))
	r.Fields = map[string]any{"field": "customRoutingPresetId"}
	return r
}

func protectedSquad() *kernel.Refusal {
	return kernel.Refuse("PROTECTED", `The "All" squad is system-managed and cannot be modified or deleted`)
}

func wantedExits(ctx context.Context, reader *topology.Reader, acl []ExitEntry) ([]ExitRow, []uuid.UUID, error) {
	var live, off []uuid.UUID
	for _, entry := range acl {
		selection := entry.DirectionIDs
		if selection == nil {
			selection = entry.ExitNodeIDs
		}
		if len(selection) == 0 {
			off = append(off, entry.CascadeID)
		} else {
			live = append(live, entry.CascadeID)
		}
	}
	if len(live) == 0 {
		return nil, off, nil
	}
	byID, err := reader.SquadExits(ctx, live)
	if err != nil {
		return nil, nil, fmt.Errorf("read squad exits: %w", err)
	}
	for _, id := range live {
		c := byID[id]
		if c != nil && (c.EntryProtocol == "amneziawg" || c.EntryProtocol == "hysteria") {
			return nil, nil, invalidExit(fmt.Sprintf(`cascade "%s" is entered through %s, which hands every user to the chain without telling them apart, so its ways out cannot be narrowed for a squad. Switch the cascade on or off for the squad instead.`, c.Name, c.EntryProtocol))
		}
	}
	var rows []ExitRow
	for _, entry := range acl {
		var dirs map[uuid.UUID][]uuid.UUID
		if c := byID[entry.CascadeID]; c != nil {
			dirs = c.Directions
		}
		picked := make(map[uuid.UUID]bool)
		for _, id := range entry.DirectionIDs {
			if _, ok := dirs[id]; !ok {
				return nil, nil, invalidExit(fmt.Sprintf("direction %s is not a direction of cascade %s", id, entry.CascadeID))
			}
			picked[id] = true
		}
		if entry.DirectionIDs == nil {
			seen := make(map[uuid.UUID]bool)
			for _, id := range entry.ExitNodeIDs {
				if seen[id] {
					continue
				}
				seen[id] = true
				if len(dirs) == 0 {
					rows = append(rows, ExitRow{CascadeID: entry.CascadeID, ExitNodeID: &id})
					continue
				}
				match := false
				for direction, pool := range dirs {
					if slices.Contains(pool, id) {
						picked[direction] = true
						match = true
					}
				}
				if !match {
					return nil, nil, invalidExit(fmt.Sprintf("node %s is in no direction of cascade %s", id, entry.CascadeID))
				}
			}
		}
		for id := range picked {
			rows = append(rows, ExitRow{CascadeID: entry.CascadeID, DirectionID: &id})
		}
	}
	return rows, off, nil
}
