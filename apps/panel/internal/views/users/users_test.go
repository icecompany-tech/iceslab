package users_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/users"
)

type fake struct {
	cols  subscribers.UserPresets
	names map[uuid.UUID]string
	last  *delivery.Request
	rule  *delivery.Rule
	ua    *string
}

func (f *fake) OfUser(context.Context, uuid.UUID) (subscribers.UserPresets, bool, error) {
	return f.cols, true, nil
}
func (f *fake) Names(context.Context, []uuid.UUID) (map[uuid.UUID]string, error) { return f.names, nil }
func (f *fake) RoutingPreset(context.Context) (string, error)                    { return "ru-split", nil }
func (f *fake) Last(context.Context, uuid.UUID) (*delivery.Request, error)       { return f.last, nil }
func (f *fake) Match(_ context.Context, ua *string) (*delivery.Rule, error) {
	f.ua = ua
	return f.rule, nil
}

func s(v string) *string { return &v }

// Two squads on two presets disagree: the panel default serves, and the card says so.
func TestSquadsThatDisagreeFallToThePanel(t *testing.T) {
	f := &fake{cols: subscribers.UserPresets{Squads: []subscribers.PresetColumns{{RoutingPreset: s("cn-split")}, {RoutingPreset: s("proxy-all")}}}}
	d, err := users.New(f, f, f, f).Delivery(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if !d.Routing.SquadConflict || d.Routing.Source != "global" || d.Routing.Effective != "ru-split" || d.Routing.Squad != nil {
		t.Fatalf("got %+v", d.Routing)
	}
}

// The user's own preset wins and is served over proxy-all; the built-in fields
// stay null for it.
func TestAnOwnUserPresetWins(t *testing.T) {
	own := uuid.New()
	f := &fake{
		cols:  subscribers.UserPresets{User: subscribers.PresetColumns{CustomID: &own, RoutingPreset: s("cn-split")}, Squads: []subscribers.PresetColumns{{RoutingPreset: s("cn-split")}}},
		names: map[uuid.UUID]string{own: "офис"},
	}
	d, _ := users.New(f, f, f, f).Delivery(context.Background(), uuid.New())
	r := d.Routing
	if r.Source != "user" || r.Effective != "proxy-all" || r.User != nil || r.EffectivePreset.BuiltIn || r.EffectivePreset.Name != "офис" || r.Squad == nil || *r.Squad != "cn-split" {
		t.Fatalf("got %+v", r)
	}
}

// The format follows the rule that matched the last request's User-Agent.
func TestTheFormatFollowsTheLastRequest(t *testing.T) {
	at := time.Date(2026, 11, 30, 8, 0, 0, 123456000, time.UTC)
	f := &fake{last: &delivery.Request{UserAgent: s("Happ/1.0"), RequestedAt: at}, rule: &delivery.Rule{Name: "Happ", Format: "xrayjson"}}
	d, _ := users.New(f, f, f, f).Delivery(context.Background(), uuid.New())
	if d.Format.Effective != "xrayjson" || d.Format.Source != "srr" || *d.Format.RuleName != "Happ" || *d.Format.LastRequestedAt != "2026-11-30T08:00:00.123Z" || *f.ua != "Happ/1.0" {
		t.Fatalf("got %+v", d.Format)
	}
}
