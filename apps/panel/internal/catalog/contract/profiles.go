package contract

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Profile is a stored profile with the number of its bindings, enabled or not.
type Profile struct {
	ID           uuid.UUID
	Name         string
	Protocol     string
	Engine       *string
	AwgProtocol  *int16
	Description  *string
	Config       json.RawMessage
	Enabled      bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
	BindingCount int
}

// ProfileFilter narrows the profiles; nil asks nothing.
type ProfileFilter struct {
	Protocol  *string
	ProfileID *uuid.UUID
}

// ServingBinding is an enabled binding of a profile with its enabled hosts: what
// hands the profile's key out. Whether its node is deleted is Fleet's to say.
type ServingBinding struct {
	ID     uuid.UUID
	NodeID uuid.UUID
	Hosts  []uuid.UUID
}

// Profiles answers the questions about profiles the contexts above may ask.
type Profiles struct{ store *store }

// List gives the profiles by protocol and name.
func (p *Profiles) List(ctx context.Context, f ProfileFilter) ([]Profile, error) {
	return p.store.profiles(ctx, f)
}

// ServingBindings gives the enabled bindings of a profile.
func (p *Profiles) ServingBindings(ctx context.Context, profile uuid.UUID) ([]ServingBinding, error) {
	return p.store.servingBindings(ctx, profile)
}

// EffectiveEngine is the engine that renders a profile: the pinned one, or the
// protocol's own core (packages/shared/src/adapters.ts:10-23).
func EffectiveEngine(protocol string, engine *string) string {
	if engine != nil {
		return *engine
	}
	native := map[string]string{"shadowsocks": "xray", "tuic": "singbox", "anytls": "singbox", "shadowtls": "singbox"}
	if e, ok := native[protocol]; ok {
		return e
	}
	return protocol
}
