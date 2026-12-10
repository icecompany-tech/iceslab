// Package edits describes the facts the routing writers ask other contexts for.
package edits

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
type PresetReferences interface {
	PresetUse(context.Context, pgx.Tx, uuid.UUID) (PresetUse, error)
	ClearDeletedPresetUsers(context.Context, pgx.Tx, uuid.UUID) error
}
type PolicyReferences interface {
	LivePolicyEntries(context.Context, pgx.Tx) ([]uuid.UUID, error)
	PolicyHolders(context.Context, pgx.Tx, uuid.UUID) ([]Cascade, error)
}
type OutboundReferences interface {
	OutboundDirections(context.Context, pgx.Tx, uuid.UUID) ([]Direction, error)
	OutboundRedrawNodes(context.Context, pgx.Tx, uuid.UUID) ([]uuid.UUID, error)
}
type Queue interface {
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}
