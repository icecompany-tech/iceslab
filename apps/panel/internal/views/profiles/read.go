// Package profiles is the profiles as the admin API shows them: the profile from
// Catalog with who it reaches from Subscribers, what a new key would cost, and which
// subscription formats carry it by Delivery's rules (03-domain.md, section 6,
// «Экраны»). The addresses are the old ones.
package profiles

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// Profile is one profile as the admin API gives it.
type Profile struct {
	ID              uuid.UUID       `json:"id"`
	Name            string          `json:"name"`
	Protocol        string          `json:"protocol"`
	Engine          *string         `json:"engine"`
	EffectiveEngine string          `json:"effectiveEngine"`
	Description     *string         `json:"description"`
	Config          json.RawMessage `json:"config"`
	Enabled         bool            `json:"enabled"`
	AwgProtocol     *int16          `json:"awgProtocol"`
	BindingCount    int             `json:"bindingCount"`
	UserCount       int             `json:"userCount"`
	CreatedAt       string          `json:"createdAt"`
	UpdatedAt       string          `json:"updatedAt"`
}

// KeyImpact is what a new key pair on the profile would cost, counted
// (profiles.key-impact.ts:16-29).
type KeyImpact struct {
	Hosts    int `json:"hosts"`
	Nodes    int `json:"nodes"`
	Bindings int `json:"bindings"`
	Users    int `json:"users"`
	Configs  int `json:"configs"`
}

// Format is what one subscription format answers about the profile.
type Format struct {
	Format  string  `json:"format"`
	Carried bool    `json:"carried"`
	Why     string  `json:"why"`
	Reason  *string `json:"reason"`
}

// Formats is the profile's door and every format's answer.
type Formats struct {
	Door    string   `json:"door"`
	Formats []Format `json:"formats"`
}

// CodeNotFound is the refusal of a profile id of nothing.
const CodeNotFound = "NOT_FOUND"

// Protocols are what a profile may be stored with, in the order the old schema
// lists them (profiles.schemas.ts:31-47).
func Protocols() []string {
	return []string{"hysteria", "xray", "amneziawg", "naive", "shadowsocks", "mtproto", "mieru", "tuic", "anytls", "shadowtls"}
}

// SecurityLayers are what the formats route takes as the host's override.
func SecurityLayers() []string { return []string{"default", "tls", "none"} }

type profileRows interface {
	List(ctx context.Context, f catalog.ProfileFilter) ([]catalog.Profile, error)
	ServingBindings(ctx context.Context, profile uuid.UUID) ([]catalog.ServingBinding, error)
}

type nodeFacts interface {
	Facts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]fleet.Facts, error)
}

type reach interface {
	UsersOfProfiles(ctx context.Context, profiles []uuid.UUID) (map[uuid.UUID]int, error)
	GrantsOf(ctx context.Context, profile uuid.UUID) ([]subscribers.Grant, error)
}

// View puts the contexts together.
type View struct {
	profiles profileRows
	nodes    nodeFacts
	reach    reach
}

// New builds the view.
func New(p profileRows, n nodeFacts, r reach) *View {
	return &View{profiles: p, nodes: n, reach: r}
}

// List gives the profiles by protocol and name, of one protocol when asked.
func (v *View) List(ctx context.Context, protocol *string) ([]Profile, error) {
	rows, err := v.profiles.List(ctx, catalog.ProfileFilter{Protocol: protocol})
	if err != nil {
		return nil, fmt.Errorf("profiles: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	users, err := v.reach.UsersOfProfiles(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("profile reach: %w", err)
	}
	out := make([]Profile, 0, len(rows))
	for _, r := range rows {
		out = append(out, publicOf(r, users[r.ID]))
	}
	return out, nil
}

// Get gives one profile.
func (v *View) Get(ctx context.Context, id uuid.UUID) (Profile, error) {
	p, err := v.one(ctx, id)
	if err != nil {
		return Profile{}, err
	}
	users, err := v.reach.UsersOfProfiles(ctx, []uuid.UUID{id})
	if err != nil {
		return Profile{}, fmt.Errorf("profile reach: %w", err)
	}
	return publicOf(p, users[id]), nil
}

// KeyImpact counts what serves the profile: enabled hosts of enabled bindings on
// nodes not deleted, and per person the union of the hosts their squads hand out.
// A squad with no host rows hands out every host (profiles.key-impact.ts:31-92).
func (v *View) KeyImpact(ctx context.Context, id uuid.UUID) (KeyImpact, error) {
	if _, err := v.one(ctx, id); err != nil {
		return KeyImpact{}, err
	}
	bindings, err := v.profiles.ServingBindings(ctx, id)
	if err != nil {
		return KeyImpact{}, fmt.Errorf("serving bindings: %w", err)
	}
	nodeIDs := make([]uuid.UUID, 0, len(bindings))
	for _, b := range bindings {
		nodeIDs = append(nodeIDs, b.NodeID)
	}
	facts, err := v.nodes.Facts(ctx, nodeIDs)
	if err != nil {
		return KeyImpact{}, fmt.Errorf("node facts: %w", err)
	}
	var out KeyImpact
	hosts := map[uuid.UUID]bool{}
	var hostOrder []uuid.UUID
	nodes := map[uuid.UUID]bool{}
	for _, b := range bindings {
		if f, ok := facts[b.NodeID]; !ok || f.Deleted {
			continue
		}
		out.Bindings++
		nodes[b.NodeID] = true
		for _, h := range b.Hosts {
			if !hosts[h] {
				hosts[h] = true
				hostOrder = append(hostOrder, h)
			}
		}
	}
	out.Hosts, out.Nodes = len(hosts), len(nodes)
	grants, err := v.reach.GrantsOf(ctx, id)
	if err != nil {
		return KeyImpact{}, fmt.Errorf("grants: %w", err)
	}
	perUser := map[uuid.UUID]map[uuid.UUID]bool{}
	for _, g := range grants {
		visible := hostOrder
		if g.Narrowed {
			visible = nil
			for _, h := range g.Hosts {
				if hosts[h] {
					visible = append(visible, h)
				}
			}
		}
		if len(visible) == 0 {
			continue
		}
		for _, m := range g.Members {
			if perUser[m] == nil {
				perUser[m] = map[uuid.UUID]bool{}
			}
			for _, h := range visible {
				perUser[m][h] = true
			}
		}
	}
	out.Users = len(perUser)
	for _, set := range perUser {
		out.Configs += len(set)
	}
	return out, nil
}

// Formats answers, for every subscription format, whether it carries the profile and
// why not: the door first, then for an xray door its transport
// (profile-formats.ts:58-91). hostLayer is the host's own override, "" or default
// meaning the profile's.
func (v *View) Formats(ctx context.Context, id uuid.UUID, hostLayer string) (Formats, error) {
	p, err := v.one(ctx, id)
	if err != nil {
		return Formats{}, err
	}
	var cfg struct {
		Subprotocol *string `json:"subprotocol"`
		Security    any     `json:"security"`
		Method      any     `json:"method"`
		Network     any     `json:"network"`
		XhttpMode   any     `json:"xhttpMode"`
	}
	_ = json.Unmarshal(p.Config, &cfg) // a config that is not an object answers as an empty one
	var sub *string
	if p.Protocol == "xray" {
		sub = cfg.Subprotocol
	}
	door := delivery.DoorOf(p.Protocol, sub)
	security := ""
	if p.Protocol == "xray" {
		security = delivery.ClientSecurityLayer(cfg.Subprotocol, stringOf(cfg.Security), hostLayer)
	}
	var ssMethod *string
	if p.Protocol == "shadowsocks" {
		ssMethod = stringOf(cfg.Method)
	}
	network, mode := deref(stringOf(cfg.Network)), deref(stringOf(cfg.XhttpMode))
	out := Formats{Door: door, Formats: make([]Format, 0, len(delivery.FormatNames()))}
	for _, f := range delivery.FormatNames() {
		carried, why := delivery.FormatCarries(f, door, security, ssMethod)
		if !carried {
			out.Formats = append(out.Formats, Format{Format: f, Why: why, Reason: ptr("door")})
			continue
		}
		if table := transportFormatOf(f, door); table != "" && !delivery.TransportServed(table, door, network, mode, security) {
			out.Formats = append(out.Formats, Format{Format: f, Why: delivery.WhyLacksTransport, Reason: ptr("transport")})
			continue
		}
		out.Formats = append(out.Formats, Format{Format: f, Carried: true, Why: why})
	}
	return out, nil
}

// transportFormatOf is the transport table's row of a format for the doors it covers,
// "" where the transport decides nothing (profile-formats.ts:99-122).
func transportFormatOf(format, door string) string {
	covered := false
	for _, d := range delivery.XrayTransportDoors() {
		covered = covered || d == door
	}
	if !covered {
		return ""
	}
	switch format {
	case "plain":
		return door + "-link"
	case "xrayjson", "xrayjson-array", "xkeen":
		return "xrayjson"
	case "clash", "mihomo":
		return "clash"
	case "stash", "clash-legacy", "singbox", "quantumultx", "loon", "surge":
		return format
	}
	return ""
}

func (v *View) one(ctx context.Context, id uuid.UUID) (catalog.Profile, error) {
	rows, err := v.profiles.List(ctx, catalog.ProfileFilter{ProfileID: &id})
	if err != nil {
		return catalog.Profile{}, fmt.Errorf("profile: %w", err)
	}
	if len(rows) == 0 {
		return catalog.Profile{}, fmt.Errorf("profile: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Profile %s not found", id)))
	}
	return rows[0], nil
}

func publicOf(p catalog.Profile, users int) Profile {
	// The column's CHECK holds it to 1 and 3; anything else reads as the 1 NULL means.
	awg := p.AwgProtocol
	if awg != nil && *awg != 1 && *awg != 3 {
		awg = nil
	}
	return Profile{
		ID: p.ID, Name: p.Name, Protocol: p.Protocol, Engine: p.Engine,
		EffectiveEngine: catalog.EffectiveEngine(p.Protocol, p.Engine), Description: p.Description,
		Config: p.Config, Enabled: p.Enabled, AwgProtocol: awg, BindingCount: p.BindingCount, UserCount: users,
		CreatedAt: httpjson.ISO(p.CreatedAt), UpdatedAt: httpjson.ISO(p.UpdatedAt),
	}
}

func stringOf(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func ptr(s string) *string { return &s }
