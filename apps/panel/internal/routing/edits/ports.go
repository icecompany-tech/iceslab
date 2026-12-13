// Package edits describes the facts the routing writers ask other contexts for.
package edits

import (
	"github.com/google/uuid"
)

type Cascade struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type Direction struct {
	CascadeID    uuid.UUID `json:"cascadeId"`
	CascadeName  string    `json:"cascadeName"`
	DirectionTag int32     `json:"directionTag"`
}

type User struct {
	ID       uuid.UUID `json:"id"`
	Username string    `json:"username"`
}

type Squad struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type PresetUse struct {
	Users      []User  `json:"users"`
	Squads     []Squad `json:"squads"`
	UserCount  int     `json:"userCount"`
	SquadCount int     `json:"squadCount"`
}
