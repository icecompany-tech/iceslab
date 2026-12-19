package contract

import (
	"context"

	"github.com/google/uuid"
)

// PresetColumns are a user's or a squad's two preset columns: a built-in key, or
// the id of an own preset, which wins.
type PresetColumns struct {
	RoutingPreset *string
	CustomID      *uuid.UUID
}

// UserPresets are a live user's preset columns and those of each of their squads.
type UserPresets struct {
	User   PresetColumns
	Squads []PresetColumns
}

// Presets reads what the subscribers are pinned to.
type Presets struct{ store *store }

// OfUser gives a live user's presets; false when there is no such user.
func (p *Presets) OfUser(ctx context.Context, user uuid.UUID) (UserPresets, bool, error) {
	return p.store.presetsOf(ctx, user)
}
