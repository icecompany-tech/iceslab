package profiles_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/profiles"
)

type fake struct {
	profile  catalog.Profile
	bindings []catalog.ServingBinding
	deleted  map[uuid.UUID]bool
	grants   []subscribers.Grant
}

func (f *fake) List(context.Context, catalog.ProfileFilter) ([]catalog.Profile, error) {
	return []catalog.Profile{f.profile}, nil
}

func (f *fake) ServingBindings(context.Context, uuid.UUID) ([]catalog.ServingBinding, error) {
	return f.bindings, nil
}

func (f *fake) Facts(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]fleet.Facts, error) {
	out := map[uuid.UUID]fleet.Facts{}
	for _, id := range ids {
		out[id] = fleet.Facts{Deleted: f.deleted[id]}
	}
	return out, nil
}

func (f *fake) UsersOfProfiles(context.Context, []uuid.UUID) (map[uuid.UUID]int, error) {
	return map[uuid.UUID]int{}, nil
}

func (f *fake) GrantsOf(context.Context, uuid.UUID) ([]subscribers.Grant, error) {
	return f.grants, nil
}

// A deleted node's binding costs nothing; a squad with host rows hands out only
// those, one without hands out all; a person in both is folded to the union.
func TestTheKeyCostCountsWhatServes(t *testing.T) {
	live, gone := uuid.New(), uuid.New()
	h1, h2, h3 := uuid.New(), uuid.New(), uuid.New()
	anna, boris := uuid.New(), uuid.New()
	f := &fake{
		profile: catalog.Profile{ID: uuid.New(), Protocol: "xray", Config: json.RawMessage(`{}`)},
		bindings: []catalog.ServingBinding{
			{ID: uuid.New(), NodeID: live, Hosts: []uuid.UUID{h1, h2}},
			{ID: uuid.New(), NodeID: gone, Hosts: []uuid.UUID{h3}},
		},
		deleted: map[uuid.UUID]bool{gone: true},
		grants: []subscribers.Grant{
			{Narrowed: true, Hosts: []uuid.UUID{h1, h3}, Members: []uuid.UUID{anna}},
			{Members: []uuid.UUID{anna, boris}},
		},
	}
	got, err := profiles.New(f, f, f).KeyImpact(context.Background(), f.profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := profiles.KeyImpact{Hosts: 2, Nodes: 1, Bindings: 1, Users: 2, Configs: 4}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func formatOf(t *testing.T, config, layer, name string) profiles.Format {
	t.Helper()
	f := &fake{profile: catalog.Profile{ID: uuid.New(), Protocol: "xray", Config: json.RawMessage(config)}}
	got, err := profiles.New(f, f, f).Formats(context.Background(), f.profile.ID, layer)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range got.Formats {
		if x.Format == name {
			return x
		}
	}
	t.Fatalf("no format %s", name)
	return profiles.Format{}
}

// Surge has no REALITY: a trojan profile on REALITY is left out by its door, the
// same profile behind a TLS host goes out. The copy never asks with ?securityLayer.
func TestAHostOnTLSOpensSurgeToTrojan(t *testing.T) {
	cfg := `{"subprotocol":"trojan","security":"reality","network":"raw"}`
	if f := formatOf(t, cfg, "", "surge"); f.Carried || f.Why != "client-lacks-protocol" || *f.Reason != "door" {
		t.Fatalf("over REALITY: %+v", f)
	}
	if f := formatOf(t, cfg, "tls", "surge"); !f.Carried || f.Reason != nil {
		t.Fatalf("over TLS: %+v", f)
	}
}

// The door is carried, the transport is not: sing-box has no XHTTP.
func TestSingBoxLeavesXHTTPOutByTransport(t *testing.T) {
	f := formatOf(t, `{"subprotocol":"vless","network":"xhttp"}`, "", "singbox")
	if f.Carried || f.Why != "client-lacks-transport" || *f.Reason != "transport" {
		t.Fatalf("got %+v", f)
	}
	// raw is the panel's links unwrapped: the transport decides nothing there.
	if f := formatOf(t, `{"subprotocol":"vless","network":"xhttp"}`, "", "raw"); !f.Carried {
		t.Fatalf("raw: %+v", f)
	}
}

func TestAnAwgGenerationOutsideTheCheckReadsAsNull(t *testing.T) {
	two, three := int16(2), int16(3)
	for _, c := range []struct {
		stored *int16
		want   *int16
	}{{&two, nil}, {&three, &three}, {nil, nil}} {
		f := &fake{profile: catalog.Profile{ID: uuid.New(), Protocol: "amneziawg", AwgProtocol: c.stored, Config: json.RawMessage(`{}`)}}
		got, err := profiles.New(f, f, f).Get(context.Background(), f.profile.ID)
		if err != nil {
			t.Fatal(err)
		}
		if (got.AwgProtocol == nil) != (c.want == nil) || (got.AwgProtocol != nil && *got.AwgProtocol != *c.want) {
			t.Fatalf("stored %v: got %v", c.stored, got.AwgProtocol)
		}
	}
}
