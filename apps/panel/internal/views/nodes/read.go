// Package nodes is the nodes as the admin API shows them: the node from Fleet, its
// push state from Provisioning, its policy and the cascades it stands in from
// Topology, the hosts its cores serve from Catalog, its geo files from the geo view,
// and what its agent says (nodes.service.ts, nodes.sync-status.ts,
// nodes.exposure.ts, node-conn-log.ts), and how a push draws its policy, from\n// Provisioning's render. The addresses are the old ones.
package nodes

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/geosets"
)

// Page is a page of nodes with the DTO fields this server renders.
type Page struct {
	Nodes  []Node   `json:"nodes"`
	Total  int      `json:"total"`
	Page   int64    `json:"page"`
	Limit  int      `json:"limit"`
	Fields []string `json:"fields"`
}

// LingeringUser is a user xray still holds connections for after taking them off.
type LingeringUser struct {
	UserID   *uuid.UUID `json:"userId"`
	Username *string    `json:"username"`
	Status   *string    `json:"status"`
	Sessions int        `json:"sessions"`
}

// Lingering is the node's last word on lingering users; nil when not checked.
type Lingering struct {
	ObservedAt string          `json:"observedAt"`
	Users      []LingeringUser `json:"users"`
}

// Card is one node with who lingers on it.
type Card struct {
	Node
	Lingering *Lingering `json:"lingering"`
}

// SlotBinding is one binding on a single-inbound adapter.
type SlotBinding struct {
	BindingID   uuid.UUID `json:"bindingId"`
	ProfileName string    `json:"profileName"`
	Port        int32     `json:"port"`
}

// SlotConflict is two or more pushed bindings on one single-inbound adapter.
type SlotConflict struct {
	Protocol        string        `json:"protocol"`
	Engine          string        `json:"engine"`
	Bindings        []SlotBinding `json:"bindings"`
	ServedBindingID uuid.UUID     `json:"servedBindingId"`
}

// ScopeGap is a binding where a squad's limit on a user does not hold.
type ScopeGap struct {
	BindingID   uuid.UUID `json:"bindingId"`
	ProfileID   uuid.UUID `json:"profileId"`
	ProfileName string    `json:"profileName"`
	Protocol    string    `json:"protocol"`
	Port        int32     `json:"port"`
	Gap         string    `json:"gap"`
}

// SyncStatus says whether the node runs the config it should.
type SyncStatus struct {
	ConfigSync
	SlotConflicts []SlotConflict `json:"slotConflicts"`
	UserScopeGaps []ScopeGap     `json:"userScopeGaps"`
}

// Exposure compares the ports ufw allows on the node with those the panel expects.
type Exposure struct {
	Checked  bool      `json:"checked"`
	Managed  *bool     `json:"managed,omitempty"`
	Expected *[]string `json:"expected,omitempty"`
	Extras   *[]string `json:"extras,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// Codes of the refusals.
const (
	CodeNotFound    = "NOT_FOUND"
	CodeUpdateAgent = "UPDATE_AGENT"
	CodeNodeFailed  = "CONN_LOG_NODE_FAILED"
)

type nodes interface {
	Page(ctx context.Context, f fleet.NodeFilter) ([]fleet.NodeRow, int, error)
	Live(ctx context.Context, id uuid.UUID) (fleet.NodeRow, bool, error)
	ChainSecret(ctx context.Context, id uuid.UUID) ([]byte, bool, error)
	PolicyDrawn(ctx context.Context, id uuid.UUID) ([]byte, error)
}

type presence interface {
	Lingering(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]fleet.Lingering, error)
}

type pushes interface {
	Of(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]provisioning.NodeSync, error)
}

type topologyReader interface {
	PoliciesOf(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]*uuid.UUID, error)
	CascadeNeeds(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID][]topology.EngineNeed, error)
	HiddenNodes(ctx context.Context) (map[uuid.UUID]topology.HidingCascade, error)
	CascadeRulesOf(ctx context.Context, node uuid.UUID) ([]topology.CascadeRule, error)
	ExposurePortCascades(ctx context.Context, node uuid.UUID, port int32, transport string) ([]string, error)
}

type pushed interface {
	Bindings(ctx context.Context, node uuid.UUID) ([]catalog.PushedBinding, error)
	HostsByEngine(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]map[string]int, error)
}

type geo interface {
	ReadUses(ctx context.Context) (geosets.Uses, error)
	NodeGeo(ctx context.Context, node uuid.UUID, uses geosets.Uses) (*geosets.Intended, error)
}

type people interface {
	ByXrayNames(ctx context.Context, emails []string) (map[string]subscribers.Person, error)
}

// Parts are what the view reads.
type Parts struct {
	Nodes    nodes
	Presence presence
	Pushes   pushes
	Topology topologyReader
	Pushed   pushed
	Geo      geo
	People   people
	Agent    fleet.Agent
	Drawings drawings
}

// View puts the contexts together.
type View struct{ p Parts }

// New builds the view.
func New(p Parts) *View { return &View{p: p} }

func (v *View) assemble(ctx context.Context, rows []fleet.NodeRow) ([]Node, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	syncs, err := v.p.Pushes.Of(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("push state: %w", err)
	}
	policies, err := v.p.Topology.PoliciesOf(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("policies: %w", err)
	}
	hidden, err := v.p.Topology.HiddenNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("hidden nodes: %w", err)
	}
	needs, err := v.p.Topology.CascadeNeeds(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("cascade needs: %w", err)
	}
	counts, err := v.p.Pushed.HostsByEngine(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("hosts by engine: %w", err)
	}
	uses, err := v.p.Geo.ReadUses(ctx)
	if err != nil {
		return nil, fmt.Errorf("geo uses: %w", err)
	}
	out := make([]Node, 0, len(rows))
	for _, r := range rows {
		n := dto(r, syncs[r.ID], policies[r.ID], counts[r.ID])
		if h, ok := hidden[r.ID]; ok {
			n.HiddenByCascade = &Hiding{CascadeID: h.CascadeID, CascadeName: h.CascadeName}
		}
		n.CascadeNeedsEngines = needsOf(needs[r.ID])
		if n.GeoIntended, err = v.p.Geo.NodeGeo(ctx, r.ID, uses); err != nil {
			return nil, fmt.Errorf("geo intended: %w", err)
		}
		out = append(out, n)
	}
	return out, nil
}

// List gives a page of the live nodes, newest first.
func (v *View) List(ctx context.Context, f fleet.NodeFilter) (Page, error) {
	rows, total, err := v.p.Nodes.Page(ctx, f)
	if err != nil {
		return Page{}, fmt.Errorf("nodes: %w", err)
	}
	list, err := v.assemble(ctx, rows)
	if err != nil {
		return Page{}, err
	}
	return Page{Nodes: list, Total: total, Page: f.Page, Limit: f.Limit, Fields: fields()}, nil
}

func (v *View) live(ctx context.Context, id uuid.UUID) (fleet.NodeRow, error) {
	r, found, err := v.p.Nodes.Live(ctx, id)
	if err != nil {
		return fleet.NodeRow{}, fmt.Errorf("node: %w", err)
	}
	if !found {
		return fleet.NodeRow{}, fmt.Errorf("node: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Node %s not found", id)))
	}
	return r, nil
}

// Get gives one node with who lingers on it.
func (v *View) Get(ctx context.Context, id uuid.UUID) (Card, error) {
	r, err := v.live(ctx, id)
	if err != nil {
		return Card{}, err
	}
	list, err := v.assemble(ctx, []fleet.NodeRow{r})
	if err != nil {
		return Card{}, err
	}
	lingering, err := v.lingering(ctx, id)
	if err != nil {
		return Card{}, err
	}
	return Card{Node: list[0], Lingering: lingering}, nil
}

// lingering is nodeLingering (lingering.ts:104-115).
func (v *View) lingering(ctx context.Context, id uuid.UUID) (*Lingering, error) {
	stored, err := v.p.Presence.Lingering(ctx, []uuid.UUID{id})
	if err != nil {
		return nil, fmt.Errorf("lingering: %w", err)
	}
	s, ok := stored[id]
	if !ok {
		return nil, nil
	}
	emails := make([]string, 0, len(s.Users))
	for _, l := range s.Users {
		emails = append(emails, l.Email)
	}
	people, err := v.p.People.ByXrayNames(ctx, emails)
	if err != nil {
		return nil, fmt.Errorf("lingering users: %w", err)
	}
	out := &Lingering{ObservedAt: s.ObservedAt, Users: []LingeringUser{}}
	for _, l := range s.Users {
		u := LingeringUser{Sessions: l.Sessions}
		if p, ok := people[l.Email]; ok {
			id, name := p.ID, p.Username
			u.UserID, u.Username = &id, &name
			if slices.Contains([]string{"active", "disabled", "expired", "limited"}, p.Status) {
				st := p.Status
				u.Status = &st
			}
		}
		out.Users = append(out.Users, u)
	}
	return out, nil
}

// SyncStatus is getNodeSyncStatus (nodes.sync-status.ts:67-89): applied by revision.
func (v *View) SyncStatus(ctx context.Context, id uuid.UUID) (SyncStatus, error) {
	r, found, err := v.p.Nodes.Live(ctx, id)
	if err != nil {
		return SyncStatus{}, fmt.Errorf("node: %w", err)
	}
	if !found {
		return SyncStatus{}, fmt.Errorf("node sync status: %w", kernel.Refuse(CodeNotFound, ""))
	}
	syncs, err := v.p.Pushes.Of(ctx, []uuid.UUID{id})
	if err != nil {
		return SyncStatus{}, fmt.Errorf("push state: %w", err)
	}
	out := SyncStatus{ConfigSync: configSync(r, syncs[id])}
	bindings, err := v.p.Pushed.Bindings(ctx, id)
	if err != nil {
		return SyncStatus{}, fmt.Errorf("pushed bindings: %w", err)
	}
	out.SlotConflicts, out.UserScopeGaps = slotConflicts(bindings), scopeGaps(bindings)
	return out, nil
}

// adapterSlot is the adapter a profile is handed to on the agent (adapters.ts:31-38).
func adapterSlot(protocol string, engine *string, awg *int16) string {
	if protocol == "amneziawg" {
		if awg != nil && *awg == 3 {
			return "amneziawg|3"
		}
		return "amneziawg|1"
	}
	return protocol + "|" + catalog.EffectiveEngine(protocol, engine)
}

func multiInbound(slot string) bool {
	return slices.Contains([]string{"xray|xray", "mieru|mieru", "xray|singbox", "tuic|singbox", "anytls|singbox",
		"hysteria|singbox", "shadowsocks|singbox", "shadowtls|singbox"}, slot)
}

// slotConflicts is adapterSlotConflicts (node-adapter-slot.ts:84-109): by port, the
// node serves the last.
func slotConflicts(bindings []catalog.PushedBinding) []SlotConflict {
	var order []string
	held := map[string][]catalog.PushedBinding{}
	for _, b := range bindings {
		slot := adapterSlot(b.Protocol, b.Engine, b.AwgProtocol)
		if multiInbound(slot) {
			continue
		}
		if _, seen := held[slot]; !seen {
			order = append(order, slot)
		}
		held[slot] = append(held[slot], b)
	}
	out := []SlotConflict{}
	for _, slot := range order {
		list := held[slot]
		if len(list) < 2 {
			continue
		}
		protocol, engine, _ := strings.Cut(slot, "|")
		c := SlotConflict{Protocol: protocol, Engine: engine, ServedBindingID: list[len(list)-1].ID}
		for _, b := range list {
			c.Bindings = append(c.Bindings, SlotBinding{BindingID: b.ID, ProfileName: b.ProfileName, Port: b.Port})
		}
		out = append(out, c)
	}
	return out
}

// scopeGaps is nodeUserScopeGaps (node-user-scope.ts:26-58) with userScopeGap.
func scopeGaps(bindings []catalog.PushedBinding) []ScopeGap {
	type row struct {
		b    catalog.PushedBinding
		slot string
		gap  string
	}
	rows := make([]row, 0, len(bindings))
	perSlot := map[string]int{}
	for _, b := range bindings {
		engine := catalog.EffectiveEngine(b.Protocol, b.Engine)
		slot := adapterSlot(b.Protocol, &engine, b.AwgProtocol)
		gap := ""
		switch {
		case b.Protocol == "mtproto":
			gap = "shared-secret"
		case multiInbound(slot) && !slices.Contains([]string{"amneziawg", "singbox", "xray"}, engine):
			gap = "shared-users"
		}
		rows = append(rows, row{b: b, slot: slot, gap: gap})
		perSlot[slot]++
	}
	out := []ScopeGap{}
	for _, r := range rows {
		if r.gap == "shared-secret" || (r.gap == "shared-users" && perSlot[r.slot] >= 2) {
			out = append(out, ScopeGap{
				BindingID: r.b.ID, ProfileID: r.b.ProfileID, ProfileName: r.b.ProfileName,
				Protocol: r.b.Protocol, Port: r.b.Port, Gap: r.gap,
			})
		}
	}
	return out
}

// ChainSecret is the node's chain secret as both sides spell it, base64url; nil
// while none was minted.
func (v *View) ChainSecret(ctx context.Context, id uuid.UUID) (*string, error) {
	if _, err := v.live(ctx, id); err != nil {
		return nil, err
	}
	secret, found, err := v.p.Nodes.ChainSecret(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("chain secret: %w", err)
	}
	if !found {
		return nil, fmt.Errorf("no node %s", id)
	}
	if secret == nil {
		return nil, nil
	}
	s := base64.RawURLEncoding.EncodeToString(secret)
	return &s, nil
}

// ConnLog asks the agent for the connection lines an older agent left in the
// node's logs (node-conn-log.ts:44-51).
func (v *View) ConnLog(ctx context.Context, id uuid.UUID) (json.RawMessage, error) {
	r, found, err := v.p.Nodes.Live(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	if !found {
		return nil, fmt.Errorf("node connection log: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("node %s not found", id)))
	}
	answer, err := v.p.Agent.ConnLog(ctx, r.Address)
	if err == nil {
		return answer, nil
	}
	var ae *fleet.AgentError
	if errors.As(err, &ae) && ae.Status == 404 {
		return nil, fmt.Errorf("node connection log: %w", kernel.Refuse(CodeUpdateAgent, fmt.Sprintf("node %s: the agent does not read the host's logs, update it", r.Name)))
	}
	return nil, fmt.Errorf("node connection log: %w", kernel.Refuse(CodeNodeFailed, fmt.Sprintf("node %s: %s", r.Name, firstUnits(err.Error(), 300))))
}

type connLogClearer interface {
	ClearConnLog(context.Context, string) (json.RawMessage, error)
}

// ClearConnLog asks the node to clear the legacy connection lines and returns
// the agent's redacted outcome. Older agents are reported as update-required.
func (v *View) ClearConnLog(ctx context.Context, id uuid.UUID) (json.RawMessage, error) {
	r, found, err := v.p.Nodes.Live(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	if !found {
		return nil, fmt.Errorf("clear node connection log: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("node %s not found", id)))
	}
	clearer, ok := v.p.Agent.(connLogClearer)
	if !ok {
		return nil, fmt.Errorf("clear node connection log: %w", kernel.Refuse(CodeUpdateAgent, fmt.Sprintf("node %s: the agent does not clear host logs, update it", r.Name)))
	}
	answer, err := clearer.ClearConnLog(ctx, r.Address)
	if err == nil {
		return answer, nil
	}
	var ae *fleet.AgentError
	if errors.As(err, &ae) && ae.Status == 404 {
		return nil, fmt.Errorf("clear node connection log: %w", kernel.Refuse(CodeUpdateAgent, fmt.Sprintf("node %s: the agent does not clear host logs, update it", r.Name)))
	}
	return nil, fmt.Errorf("clear node connection log: %w", kernel.Refuse(CodeNodeFailed, fmt.Sprintf("node %s: %s", r.Name, firstUnits(err.Error(), 300))))
}

// firstUnits is String.prototype.slice(0, n): n UTF-16 units.
func firstUnits(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}

// Exposure compares the ports ufw allows with the expected set: SSH, the agent's
// port, ACME's 80 and every pushed binding by its protocols (nodes.exposure.ts:73-103).
// Advisory: an agent that cannot be asked answers checked false.
func (v *View) Exposure(ctx context.Context, id uuid.UUID) (Exposure, error) {
	r, found, err := v.p.Nodes.Live(ctx, id)
	if err != nil {
		return Exposure{}, fmt.Errorf("node: %w", err)
	}
	if !found {
		return Exposure{Note: "node not found"}, nil
	}
	ufw, err := v.p.Agent.UfwPorts(ctx, r.Address)
	if err != nil {
		var ae *fleet.AgentError
		if errors.As(err, &ae) {
			return Exposure{Note: "agent: " + ae.Message}, nil
		}
		return Exposure{Note: "node unreachable"}, nil
	}
	if !ufw.Managed {
		f := false
		return Exposure{Managed: &f, Note: "ufw not installed on node"}, nil
	}
	bindings, err := v.p.Pushed.Bindings(ctx, id)
	if err != nil {
		return Exposure{}, fmt.Errorf("pushed bindings: %w", err)
	}
	expected := map[string]bool{"22/tcp": true, agentPort(r.Address) + "/tcp": true, "80/tcp": true}
	for _, b := range bindings {
		for _, proto := range protos(b.Protocol) {
			expected[strconv.Itoa(int(b.Port))+"/"+proto] = true
		}
	}
	extras := []string{}
	for _, p := range ufw.Ports {
		if spec := strconv.Itoa(p.Port) + "/" + p.Proto; !expected[spec] {
			// Cascade ownership only suppresses a false extra. Expected remains
			// the ordinary public profile set because missing cascade listeners
			// are outside this advisory's boundary.
			owners, err := v.p.Topology.ExposurePortCascades(ctx, id, int32(p.Port), p.Proto)
			if err != nil {
				return Exposure{}, fmt.Errorf("cascade ports: %w", err)
			}
			if len(owners) == 0 {
				extras = append(extras, spec)
			}
		}
	}
	list := make([]string, 0, len(expected))
	for spec := range expected {
		list = append(list, spec)
	}
	slices.SortFunc(list, compareUTF16)
	slices.SortFunc(extras, compareUTF16)
	t := true
	return Exposure{Checked: true, Managed: &t, Expected: &list, Extras: &extras}, nil
}

// agentPort is the port of host[:port], 1337 by default or when it is not a number.
func agentPort(address string) string {
	if !strings.Contains(address, ":") {
		return "1337"
	}
	last := address[strings.LastIndex(address, ":")+1:]
	n, err := strconv.ParseFloat(strings.TrimSpace(last), 64)
	if strings.TrimSpace(last) == "" || err != nil || n == 0 {
		return "1337"
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}

// protos are the protocols ufw opens for a protocol (protosForProtocol).
func protos(protocol string) []string {
	switch protocol {
	case "hysteria", "amneziawg", "tuic":
		return []string{"udp"}
	case "shadowsocks", "mieru":
		return []string{"tcp", "udp"}
	}
	return []string{"tcp"}
}

func compareUTF16(a, b string) int {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
}
