// Package namedoutbounds is the named outbounds as the admin API shows them: the
// outbound from Routing and who stands on it from Topology, a level above it
// (03-domain.md, section 6, «Экраны»). The address is the old one.
package namedoutbounds

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// Use is one cascade direction standing on the outbound.
type Use struct {
	CascadeID    uuid.UUID `json:"cascadeId"`
	CascadeName  string    `json:"cascadeName"`
	DirectionTag int32     `json:"directionTag"`
}

// Outbound carries the complete config until the HTTP reader policy is applied.
type Outbound struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	CountryCode *string   `json:"countryCode"`
	Config      any       `json:"config"`
	UsedBy      []Use     `json:"usedBy"`
	CreatedAt   string    `json:"createdAt"`
	UpdatedAt   string    `json:"updatedAt"`
}

type outbounds interface {
	List(ctx context.Context) ([]routing.NamedOutbound, error)
	Get(ctx context.Context, id uuid.UUID) (routing.NamedOutbound, error)
}

type uses interface {
	OutboundUses(ctx context.Context) (map[uuid.UUID][]topology.OutboundUse, error)
}

// View puts the two contexts together.
type View struct {
	outbounds outbounds
	uses      uses
}

// New builds the view.
func New(o outbounds, u uses) *View { return &View{outbounds: o, uses: u} }

// List gives every outbound by name.
func (v *View) List(ctx context.Context) ([]Outbound, error) {
	rows, err := v.outbounds.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("named outbounds: %w", err)
	}
	used, err := v.uses.OutboundUses(ctx)
	if err != nil {
		return nil, fmt.Errorf("named outbound uses: %w", err)
	}
	out := make([]Outbound, 0, len(rows))
	for _, r := range rows {
		out = append(out, toOutbound(r, used[r.ID]))
	}
	return out, nil
}

// Get gives one outbound; a refusal from Routing goes up as it is.
func (v *View) Get(ctx context.Context, id uuid.UUID) (Outbound, error) {
	row, err := v.outbounds.Get(ctx, id)
	if err != nil {
		return Outbound{}, err //nolint:wrapcheck // Routing's refusal is the answer, wrapping would hide its code
	}
	used, err := v.uses.OutboundUses(ctx)
	if err != nil {
		return Outbound{}, fmt.Errorf("named outbound uses: %w", err)
	}
	return toOutbound(row, used[row.ID]), nil
}

// toOutbound sorts the uses as the old mapper does: cascade name by localeCompare,
// then the tag (named-outbounds.mapper.ts:47).
func toOutbound(r routing.NamedOutbound, uses []topology.OutboundUse) Outbound {
	usedBy := make([]Use, 0, len(uses))
	for _, u := range uses {
		usedBy = append(usedBy, Use(u))
	}
	slices.SortStableFunc(usedBy, func(a, b Use) int {
		if c := names.Compare(a.CascadeName, b.CascadeName); c != 0 {
			return c
		}
		return cmp.Compare(a.DirectionTag, b.DirectionTag)
	})
	config := r.Config
	if config == nil {
		config = map[string]any{}
	}
	return Outbound{
		ID:          r.ID,
		Name:        r.Name,
		Type:        r.Type,
		CountryCode: r.CountryCode,
		Config:      config,
		UsedBy:      usedBy,
		CreatedAt:   httpjson.ISO(r.CreatedAt),
		UpdatedAt:   httpjson.ISO(r.UpdatedAt),
	}
}
