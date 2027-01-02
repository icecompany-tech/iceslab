// Package hosts is the hosts as the admin API shows them: the host from Catalog, who
// it reaches from Subscribers, the cascade hiding its node from Topology, and who still
// holds its old link from Delivery (03-domain.md, section 6, В«Р­РєСЂР°РЅС‹В»). The addresses
// are the old ones.
package hosts

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// Reach is who is handed a host, people counted once.
type Reach struct {
	Squads int `json:"squads"`
	Users  int `json:"users"`
}

// Hiding names the cascade that keeps the host out of every subscription.
type Hiding struct {
	CascadeID   uuid.UUID `json:"cascadeId"`
	CascadeName string    `json:"cascadeName"`
}

// Host is one host as the admin API gives it. Reach is only on the list.
type Host struct {
	Reach               *Reach    `json:"reach,omitempty"`
	ConfigChangedAt     string    `json:"configChangedAt"`
	HiddenByCascade     *Hiding   `json:"hiddenByCascade"`
	ID                  uuid.UUID `json:"id"`
	BindingID           uuid.UUID `json:"bindingId"`
	Remark              string    `json:"remark"`
	Priority            int32     `json:"priority"`
	Enabled             bool      `json:"enabled"`
	AddressOverride     *string   `json:"addressOverride"`
	PortOverride        *int32    `json:"portOverride"`
	SniOverride         *string   `json:"sniOverride"`
	HostHeaderOverride  *string   `json:"hostHeaderOverride"`
	PathOverride        *string   `json:"pathOverride"`
	FingerprintOverride *string   `json:"fingerprintOverride"`
	Alpn                []string  `json:"alpn"`
	AllowInsecure       bool      `json:"allowInsecure"`
	SecurityLayer       string    `json:"securityLayer"`
	DisableForFormats   []string  `json:"disableForFormats"`
	ServerDescription   *string   `json:"serverDescription"`
	IsHidden            bool      `json:"isHidden"`
	CreatedAt           string    `json:"createdAt"`
	UpdatedAt           string    `json:"updatedAt"`
}

// Freshness is who still holds the old link of a host.
type Freshness struct {
	ConfigChangedAt string `json:"configChangedAt"`
	Current         int    `json:"current"`
	Stale           int    `json:"stale"`
	Total           int    `json:"total"`
	NeverFetched    int    `json:"neverFetched"`
	RetentionDays   int    `json:"retentionDays"`
}

// CodeNotFound is the refusal of a host id of nothing.
const CodeNotFound = "NOT_FOUND"

type hostRows interface {
	List(ctx context.Context, f catalog.HostFilter) ([]catalog.Host, error)
}

type nodeStamps interface {
	LinkStamps(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]time.Time, error)
}

type hiddenNodes interface {
	HiddenNodes(ctx context.Context) (map[uuid.UUID]topology.HidingCascade, error)
}

type reach interface {
	OfHosts(ctx context.Context, hosts []subscribers.HostRef) (map[uuid.UUID]subscribers.HostReach, error)
}

type fetches interface {
	Of(ctx context.Context, users []uuid.UUID, at time.Time) (map[uuid.UUID]delivery.Fetch, error)
}

// View puts the contexts together.
type View struct {
	hosts   hostRows
	nodes   nodeStamps
	hidden  hiddenNodes
	reach   reach
	fetches fetches
}

// New builds the view.
func New(h hostRows, n nodeStamps, hid hiddenNodes, r reach, f fetches) *View {
	return &View{hosts: h, nodes: n, hidden: hid, reach: r, fetches: f}
}

// List gives the hosts in catalog order, each with its reach.
func (v *View) List(ctx context.Context, f catalog.HostFilter) ([]Host, error) {
	rows, err := v.hosts.List(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("hosts: %w", err)
	}
	refs := make([]subscribers.HostRef, 0, len(rows))
	for _, r := range rows {
		refs = append(refs, subscribers.HostRef{HostID: r.ID, ProfileID: r.ProfileID})
	}
	reaches, err := v.reach.OfHosts(ctx, refs)
	if err != nil {
		return nil, fmt.Errorf("host reach: %w", err)
	}
	out, err := v.assemble(ctx, rows)
	if err != nil {
		return nil, err
	}
	for i := range out {
		r := reaches[out[i].ID]
		out[i].Reach = &Reach{Squads: r.Squads, Users: r.Users}
	}
	return out, nil
}

// Get gives one host, without its reach.
func (v *View) Get(ctx context.Context, id uuid.UUID) (Host, error) {
	rows, err := v.hosts.List(ctx, catalog.HostFilter{HostID: &id})
	if err != nil {
		return Host{}, fmt.Errorf("host: %w", err)
	}
	if len(rows) == 0 {
		return Host{}, fmt.Errorf("host: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Host %s not found", id)))
	}
	out, err := v.assemble(ctx, rows)
	if err != nil {
		return Host{}, err
	}
	return out[0], nil
}

// Freshness counts the active subscribers the host reaches who fetched the
// subscription after its link last changed. The legacy SQL compares the stored poll
// to the millisecond link stamp with strict >; a poll exactly at that stamp is stale.
func (v *View) Freshness(ctx context.Context, id uuid.UUID) (Freshness, error) {
	rows, err := v.hosts.List(ctx, catalog.HostFilter{HostID: &id})
	if err != nil {
		return Freshness{}, fmt.Errorf("host: %w", err)
	}
	if len(rows) == 0 {
		return Freshness{}, fmt.Errorf("host freshness: %w", kernel.Refuse(CodeNotFound, ""))
	}
	h := rows[0]
	stamps, err := v.nodes.LinkStamps(ctx, []uuid.UUID{h.NodeID})
	if err != nil {
		return Freshness{}, fmt.Errorf("node stamps: %w", err)
	}
	changed := changedAt(h, stamps[h.NodeID])
	reaches, err := v.reach.OfHosts(ctx, []subscribers.HostRef{{HostID: h.ID, ProfileID: h.ProfileID}})
	if err != nil {
		return Freshness{}, fmt.Errorf("host reach: %w", err)
	}
	users := reaches[h.ID].ActiveUsers
	fetched, err := v.fetches.Of(ctx, users, changed)
	if err != nil {
		return Freshness{}, fmt.Errorf("fetches: %w", err)
	}
	out := Freshness{ConfigChangedAt: httpjson.ISO(changed), Total: len(users), RetentionDays: delivery.RequestRetentionDays}
	for _, u := range users {
		f := fetched[u]
		if f.After {
			out.Current++
		}
		if !f.Ever {
			out.NeverFetched++
		}
	}
	out.Stale = out.Total - out.Current
	return out, nil
}

func (v *View) assemble(ctx context.Context, rows []catalog.Host) ([]Host, error) {
	nodes := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		nodes = append(nodes, r.NodeID)
	}
	stamps, err := v.nodes.LinkStamps(ctx, nodes)
	if err != nil {
		return nil, fmt.Errorf("node stamps: %w", err)
	}
	hidden, err := v.hidden.HiddenNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("hidden nodes: %w", err)
	}
	out := make([]Host, 0, len(rows))
	for _, r := range rows {
		h := Host{
			ID: r.ID, BindingID: r.BindingID, Remark: r.Remark, Priority: r.Priority, Enabled: r.Enabled,
			AddressOverride: r.AddressOverride, PortOverride: r.PortOverride, SniOverride: r.SniOverride,
			HostHeaderOverride: r.HostHeaderOverride, PathOverride: r.PathOverride, FingerprintOverride: r.FingerprintOverride,
			Alpn: orEmpty(r.Alpn), AllowInsecure: r.AllowInsecure, SecurityLayer: r.SecurityLayer,
			DisableForFormats: orEmpty(r.DisableForFormats), ServerDescription: r.ServerDescription, IsHidden: r.IsHidden,
			CreatedAt: httpjson.ISO(r.CreatedAt), UpdatedAt: httpjson.ISO(r.UpdatedAt),
			ConfigChangedAt: httpjson.ISO(changedAt(r, stamps[r.NodeID])),
		}
		if c, ok := hidden[r.NodeID]; ok {
			h.HiddenByCascade = &Hiding{CascadeID: c.CascadeID, CascadeName: c.CascadeName}
		}
		out = append(out, h)
	}
	return out, nil
}

// changedAt is the newest link stamp of the host, its binding, its profile and its
// node, in milliseconds as the old backend sees them (hosts.freshness.ts:34-44).
func changedAt(h catalog.Host, node time.Time) time.Time {
	latest := h.LinkChangedAt.Truncate(time.Millisecond)
	for _, t := range []time.Time{h.BindingLinkChanged, h.ProfileLinkChanged, node} {
		if t = t.Truncate(time.Millisecond); t.After(latest) {
			latest = t
		}
	}
	return latest
}

func orEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
