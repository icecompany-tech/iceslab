// Package users is what a user is served, as opposed to what is on their row: the
// routing preset after the user, squad and panel fall-through from Subscribers and
// Routing, and the format their client's last request resolves to by Delivery's
// rules (users.delivery.ts). The address is the old one.
package users

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// PresetRef names a preset: a built-in by its key, an own one by id and name.
type PresetRef struct {
	BuiltIn bool   `json:"builtIn"`
	ID      string `json:"id"`
	Name    string `json:"name"`
}

// Routing is the preset a request from the user resolves to and where it comes from.
type Routing struct {
	Effective       string     `json:"effective"`
	Source          string     `json:"source"`
	User            *string    `json:"user"`
	Squad           *string    `json:"squad"`
	SquadConflict   bool       `json:"squadConflict"`
	Global          string     `json:"global"`
	EffectivePreset PresetRef  `json:"effectivePreset"`
	UserPreset      *PresetRef `json:"userPreset"`
	SquadPreset     *PresetRef `json:"squadPreset"`
}

// Format describes what the current rules match for the last recorded User-Agent.
type Format struct {
	Effective       string  `json:"effective"`
	Source          string  `json:"source"`
	RuleName        *string `json:"ruleName"`
	LastUserAgent   *string `json:"lastUserAgent"`
	LastRequestedAt *string `json:"lastRequestedAt"`
}

// Delivery is what the user is served.
type Delivery struct {
	Routing Routing `json:"routing"`
	Format  Format  `json:"format"`
}

// CodeUserNotFound is the refusal of an id of no live user.
const CodeUserNotFound = "USER_NOT_FOUND"

// fallbackFormat is what a client naming neither a format nor a known User-Agent gets.
const fallbackFormat = "plain"

type presets interface {
	OfUser(ctx context.Context, user uuid.UUID) (subscribers.UserPresets, bool, error)
}

type presetNames interface {
	Names(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
}

type settings interface {
	RoutingPreset(ctx context.Context) (string, error)
}

type requests interface {
	Last(ctx context.Context, user uuid.UUID) (*delivery.Request, error)
	Match(ctx context.Context, userAgent *string) (*delivery.Rule, error)
}

// View puts the contexts together.
type View struct {
	presets  presets
	names    presetNames
	settings settings
	requests requests
}

// New builds the view.
func New(p presets, n presetNames, s settings, r requests) *View {
	return &View{presets: p, names: n, settings: s, requests: r}
}

type resolved struct {
	builtIn  bool
	id, name string
}

func (r resolved) key() string {
	if r.builtIn {
		return "builtin:" + r.id
	}
	return "custom:" + r.id
}

func (r resolved) ref() *PresetRef { return &PresetRef{BuiltIn: r.builtIn, ID: r.id, Name: r.name} }

// Delivery gives what the user is served (users.delivery.ts:96-149).
func (v *View) Delivery(ctx context.Context, id uuid.UUID) (Delivery, error) {
	cols, found, err := v.presets.OfUser(ctx, id)
	if err != nil {
		return Delivery{}, fmt.Errorf("presets: %w", err)
	}
	if !found {
		return Delivery{}, fmt.Errorf("user delivery: %w", kernel.Refuse(CodeUserNotFound, ""))
	}
	var own []uuid.UUID
	for _, c := range append([]subscribers.PresetColumns{cols.User}, cols.Squads...) {
		if c.CustomID != nil {
			own = append(own, *c.CustomID)
		}
	}
	names, err := v.names.Names(ctx, own)
	if err != nil {
		return Delivery{}, fmt.Errorf("preset names: %w", err)
	}
	global, err := v.settings.RoutingPreset(ctx)
	if err != nil {
		return Delivery{}, fmt.Errorf("settings: %w", err)
	}
	last, err := v.requests.Last(ctx, id)
	if err != nil {
		return Delivery{}, fmt.Errorf("last request: %w", err)
	}

	userPreset := presetOf(cols.User, names)
	squadPreset, conflict := squadPresetOf(cols.Squads, names)
	effective := resolved{builtIn: true, id: global, name: global}
	source := "global"
	switch {
	case userPreset != nil:
		effective, source = *userPreset, "user"
	case squadPreset != nil:
		effective, source = *squadPreset, "squad"
	}
	out := Delivery{Routing: Routing{
		Effective: "proxy-all", Source: source, User: builtInKey(userPreset), Squad: builtInKey(squadPreset),
		SquadConflict: conflict, Global: global, EffectivePreset: *effective.ref(),
	}}
	// An own preset is its rules over proxy-all, the format builders' base.
	if effective.builtIn {
		out.Routing.Effective = effective.id
	}
	if userPreset != nil {
		out.Routing.UserPreset = userPreset.ref()
	}
	if squadPreset != nil {
		out.Routing.SquadPreset = squadPreset.ref()
	}

	var ua *string
	out.Format = Format{Effective: fallbackFormat, Source: "default"}
	if last != nil {
		ua = last.UserAgent
		at := httpjson.ISO(last.RequestedAt)
		out.Format.LastUserAgent, out.Format.LastRequestedAt = last.UserAgent, &at
	}
	rule, err := v.requests.Match(ctx, ua)
	if err != nil {
		return Delivery{}, fmt.Errorf("rules: %w", err)
	}
	if rule != nil {
		out.Format.Effective, out.Format.Source, out.Format.RuleName = rule.Format, "srr", &rule.Name
	}
	return out, nil
}

// presetOf is what one row holds, nil for "inherit"; a built-in key the code does
// not know is ignored (routing-presets.resolve.ts:30-36).
func presetOf(c subscribers.PresetColumns, names map[uuid.UUID]string) *resolved {
	if c.CustomID != nil {
		if name, ok := names[*c.CustomID]; ok {
			return &resolved{id: c.CustomID.String(), name: name}
		}
	}
	if c.RoutingPreset != nil && slices.Contains(appsettings.BuiltInPresets(), *c.RoutingPreset) {
		return &resolved{builtIn: true, id: *c.RoutingPreset, name: *c.RoutingPreset}
	}
	return nil
}

// squadPresetOf is the single distinct preset of the squads, by kind and id; none or
// several give nil, several also a conflict (routing-presets.resolve.ts:50-58).
func squadPresetOf(squads []subscribers.PresetColumns, names map[uuid.UUID]string) (*resolved, bool) {
	distinct := map[string]resolved{}
	for _, s := range squads {
		if p := presetOf(s, names); p != nil {
			distinct[p.key()] = *p
		}
	}
	if len(distinct) == 1 {
		for _, p := range distinct {
			return &p, false
		}
	}
	return nil, len(distinct) > 1
}

func builtInKey(p *resolved) *string {
	if p == nil || !p.builtIn {
		return nil
	}
	return &p.id
}
