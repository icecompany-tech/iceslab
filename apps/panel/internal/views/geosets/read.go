// Package geosets is the geo sets as the admin API shows them: the set from Routing,
// where its rules reach from Topology, Routing and Fleet, where the nodes stand from
// Provisioning and what they hold from Fleet (geo-sets.service.ts). The addresses are
// the old ones.
package geosets

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// Use is an owner of a reference to a set.
type Use struct {
	Kind string    `json:"kind"`
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// Current is the set's verified version.
type Current struct {
	Version      string `json:"version"`
	Sha256       string `json:"sha256"`
	SourceSha256 string `json:"sourceSha256"`
	SizeBytes    int32  `json:"sizeBytes"`
	FetchedAt    string `json:"fetchedAt"`
	TagCount     int    `json:"tagCount"`
}

// Nodes counts the nodes the set's rules reach and those behind by fact.
type Nodes struct {
	Total  int `json:"total"`
	Behind int `json:"behind"`
}

// Set is one geo set as the admin API gives it.
type Set struct {
	ID          uuid.UUID      `json:"id"`
	Name        string         `json:"name"`
	Kind        string         `json:"kind"`
	Source      map[string]any `json:"source"`
	Format      string         `json:"format"`
	Status      string         `json:"status"`
	CheckedAt   *string        `json:"checkedAt"`
	Error       *string        `json:"error"`
	Current     *Current       `json:"current"`
	UsedByRules int            `json:"usedByRules"`
	Nodes       Nodes          `json:"nodes"`
	CreatedAt   string         `json:"createdAt"`
	UpdatedAt   string         `json:"updatedAt"`
}

// PlanNode is a node a rollout reaches.
type PlanNode struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	From         *string   `json:"from"`
	FilesToSend  []string  `json:"filesToSend"`
	RestartsXray bool      `json:"restartsXray"`
}

// Break is a rule entry the version has no tag for.
type Break struct {
	Entry string `json:"entry"`
	Uses  []Use  `json:"uses"`
}

// Plan is what a rollout of the current version would do.
type Plan struct {
	Version string     `json:"version"`
	Nodes   []PlanNode `json:"nodes"`
	Breaks  []Break    `json:"breaks"`
}

// Codes of the refusals.
const (
	CodeNotFound    = "NOT_FOUND"
	CodeNotVerified = "GEO_SET_NOT_VERIFIED"
)

type sets interface {
	List(ctx context.Context) ([]routing.GeoSet, error)
	ByNames(ctx context.Context, names []string) ([]routing.GeoSet, error)
	Get(ctx context.Context, id uuid.UUID) (routing.GeoSet, bool, error)
	FilesOf(ctx context.Context, s routing.GeoSet, v routing.VersionRef, chainTags []string) ([]routing.GeoFile, error)
	Versions(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]routing.VersionRef, error)
}

type routePolicies interface {
	List(ctx context.Context) ([]routing.RoutePolicy, error)
}

type topologyReader interface {
	NodePolicyLists(ctx context.Context) ([]topology.NodePolicyLists, error)
	CascadeEnds(ctx context.Context) (entries, exits []uuid.UUID, err error)
}

type nodes interface {
	Names(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	Facts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]fleet.Facts, error)
	Resolvers(ctx context.Context) ([]fleet.Resolver, error)
	GeoFacts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*fleet.GeoFact, error)
}

type pins interface {
	GeoPins(ctx context.Context, set uuid.UUID, nodes []uuid.UUID) (map[uuid.UUID]provisioning.Pin, error)
}

// View puts the contexts together.
type View struct {
	sets     sets
	policies routePolicies
	topology topologyReader
	nodes    nodes
	pins     pins
}

// New builds the view.
func New(s sets, rp routePolicies, t topologyReader, n nodes, p pins) *View {
	return &View{sets: s, policies: rp, topology: t, nodes: n, pins: p}
}

// site is where a rule names a set, who owns it and which nodes it reaches.
type site struct {
	ref   routing.GeoRef
	owner Use
	nodes []uuid.UUID
}

// uses is collectGeoUses (geo-refs.ts:39-86): node policies reach the nodes that run
// them, route policies the entries of enabled cascades, a resolver its node.
type uses struct {
	sites []site
	exits map[uuid.UUID]bool
}

func (v *View) collect(ctx context.Context) (uses, error) {
	policies, err := v.topology.NodePolicyLists(ctx)
	if err != nil {
		return uses{}, fmt.Errorf("node policies: %w", err)
	}
	routes, err := v.policies.List(ctx)
	if err != nil {
		return uses{}, fmt.Errorf("route policies: %w", err)
	}
	resolvers, err := v.nodes.Resolvers(ctx)
	if err != nil {
		return uses{}, fmt.Errorf("resolvers: %w", err)
	}
	entries, exits, err := v.topology.CascadeEnds(ctx)
	if err != nil {
		return uses{}, fmt.Errorf("cascade ends: %w", err)
	}
	asked := slices.Clone(entries)
	for _, p := range policies {
		asked = append(asked, p.Nodes...)
	}
	facts, err := v.nodes.Facts(ctx, asked)
	if err != nil {
		return uses{}, fmt.Errorf("node facts: %w", err)
	}
	alive := func(ids []uuid.UUID) []uuid.UUID {
		var out []uuid.UUID
		for _, id := range ids {
			if f, ok := facts[id]; ok && !f.Deleted {
				out = append(out, id)
			}
		}
		return out
	}
	live := alive(entries)
	out := uses{exits: map[uuid.UUID]bool{}}
	for _, id := range exits {
		out.exits[id] = true
	}
	refs := func(list []string, field string) []routing.GeoRef {
		var r []routing.GeoRef
		for _, e := range list {
			if ref := routing.ParseGeoRef(e, field); ref != nil {
				r = append(r, *ref)
			}
		}
		return r
	}
	for _, p := range policies {
		owner := Use{Kind: "node-policy", ID: p.ID, Name: p.Name}
		running := alive(p.Nodes)
		for _, rule := range p.Rules {
			for _, ref := range append(refs(rule.Domain, "domain"), refs(rule.IP, "ip")...) {
				out.sites = append(out.sites, site{ref: ref, owner: owner, nodes: running})
			}
		}
	}
	for _, p := range routes {
		owner := Use{Kind: "route-policy", ID: p.ID, Name: p.Name}
		for _, ref := range routing.RoutePolicyGeoRefs(append(slices.Clone(p.DirectDomains), p.BlockDomains...)) {
			out.sites = append(out.sites, site{ref: ref, owner: owner, nodes: live})
		}
	}
	for _, n := range resolvers {
		owner := Use{Kind: "node-dns", ID: n.NodeID, Name: n.Name}
		for _, s := range n.Servers {
			for _, ref := range append(refs(s.Domains, "domain"), refs(s.ExpectIPs, "ip")...) {
				out.sites = append(out.sites, site{ref: ref, owner: owner, nodes: []uuid.UUID{n.NodeID}})
			}
		}
	}
	return out, nil
}

// chainTags are the tags the chain of a node reads, by set: its route policies', and
// at a cascade exit its node policy's too, lower case, sorted (geo-push.ts:105-119).
func (u uses) chainTags(node uuid.UUID, set string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range u.sites {
		if s.ref.Set != set || !slices.Contains(s.nodes, node) {
			continue
		}
		if s.owner.Kind != "route-policy" && (!u.exits[node] || s.owner.Kind != "node-policy") {
			continue
		}
		t := names.Lower(s.ref.Tag)
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	slices.SortFunc(out, compareUTF16)
	return out
}

type nodeOfSet struct {
	id   uuid.UUID
	pin  *routing.VersionRef
	fact *fleet.GeoFact
}

// nodesOf are the nodes whose rules name the set, its pin there and what each said.
func (v *View) nodesOf(ctx context.Context, s routing.GeoSet, u uses) ([]nodeOfSet, error) {
	var ids []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, x := range u.sites {
		if x.ref.Set != s.Name {
			continue
		}
		for _, id := range x.nodes {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	pinned, err := v.pins.GeoPins(ctx, s.ID, ids)
	if err != nil {
		return nil, fmt.Errorf("pins: %w", err)
	}
	versionIDs := make([]uuid.UUID, 0, len(pinned))
	for _, p := range pinned {
		versionIDs = append(versionIDs, p.VersionID)
	}
	versions, err := v.sets.Versions(ctx, versionIDs)
	if err != nil {
		return nil, fmt.Errorf("pinned versions: %w", err)
	}
	facts, err := v.nodes.GeoFacts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("geo facts: %w", err)
	}
	out := make([]nodeOfSet, 0, len(ids))
	for _, id := range ids {
		n := nodeOfSet{id: id, fact: facts[id]}
		if p, ok := pinned[id]; ok {
			if ver, ok := versions[p.VersionID]; ok {
				n.pin = &ver
			}
		}
		out = append(out, n)
	}
	return out, nil
}

// missing are the names of the wanted files the node's report does not show with
// that sha; all of them when it has not reported.
func missing(wanted []routing.GeoFile, fact *fleet.GeoFact) []string {
	onDisk := map[string]string{}
	if fact != nil {
		for _, f := range fact.Files {
			onDisk[f.Name] = f.Sha256
		}
	}
	out := []string{}
	for _, f := range wanted {
		if sha, ok := onDisk[f.Name]; fact == nil || !ok || sha != f.Sha256 {
			out = append(out, f.Name)
		}
	}
	return out
}

func (v *View) dto(ctx context.Context, s routing.GeoSet, u uses) (Set, error) {
	ns, err := v.nodesOf(ctx, s, u)
	if err != nil {
		return Set{}, err
	}
	behind := 0
	for _, n := range ns {
		var ref *routing.VersionRef
		switch {
		case n.pin != nil:
			ref = n.pin
		case s.Current != nil:
			ref = &routing.VersionRef{Version: s.Current.Version, Sha256: s.Current.Sha256, SizeBytes: s.Current.SizeBytes}
		}
		if ref == nil || n.fact == nil {
			continue
		}
		files, err := v.sets.FilesOf(ctx, s, *ref, u.chainTags(n.id, s.Name))
		if err != nil {
			return Set{}, fmt.Errorf("files: %w", err)
		}
		if len(missing(files, n.fact)) > 0 {
			behind++
		}
	}
	used := 0
	for _, x := range u.sites {
		if x.ref.Set == s.Name {
			used++
		}
	}
	out := Set{
		ID: s.ID, Name: s.Name, Kind: s.Kind, Source: sourceOf(s), Format: s.Format, Status: s.Status,
		Error: s.Error, UsedByRules: used, Nodes: Nodes{Total: len(ns), Behind: behind},
		CreatedAt: httpjson.ISO(s.CreatedAt), UpdatedAt: httpjson.ISO(s.UpdatedAt),
	}
	if s.CheckedAt != nil {
		at := httpjson.ISO(*s.CheckedAt)
		out.CheckedAt = &at
	}
	if c := s.Current; c != nil {
		out.Current = &Current{
			Version: c.Version, Sha256: c.Sha256, SourceSha256: c.SourceSha256, SizeBytes: c.SizeBytes,
			FetchedAt: httpjson.ISO(c.FetchedAt), TagCount: len(c.Tags),
		}
	}
	return out, nil
}

func sourceOf(s routing.GeoSet) map[string]any {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	switch s.SourceType {
	case "builtin":
		return map[string]any{"type": "builtin", "tag": str(s.SourceTag)}
	case "url":
		sha := "sidecar"
		if str(s.Sha256Source) == "manual" {
			sha = "manual"
		}
		hours := int32(24)
		if s.RefreshHours != nil {
			hours = *s.RefreshHours
		}
		return map[string]any{"type": "url", "url": str(s.URL), "sha256Source": sha, "refreshHours": hours}
	}
	return map[string]any{"type": "upload", "filename": str(s.Filename)}
}

// List gives every set by source type and name. The old list first wrote the
// built-in sets that were missing (ensureBuiltinSets); a read here writes nothing.
func (v *View) List(ctx context.Context) ([]Set, error) {
	all, err := v.sets.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("geo sets: %w", err)
	}
	u, err := v.collect(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Set, 0, len(all))
	for _, s := range all {
		d, err := v.dto(ctx, s, u)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func (v *View) one(ctx context.Context, id uuid.UUID) (routing.GeoSet, error) {
	s, found, err := v.sets.Get(ctx, id)
	if err != nil {
		return routing.GeoSet{}, fmt.Errorf("geo set: %w", err)
	}
	if !found {
		return routing.GeoSet{}, fmt.Errorf("geo set: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("geo set %s not found", id)))
	}
	return s, nil
}

// Get gives one set.
func (v *View) Get(ctx context.Context, id uuid.UUID) (Set, error) {
	s, err := v.one(ctx, id)
	if err != nil {
		return Set{}, err
	}
	u, err := v.collect(ctx)
	if err != nil {
		return Set{}, err
	}
	return v.dto(ctx, s, u)
}

// Plan is what a rollout of the current version would send, restart and break
// (geo-sets.service.ts:483-525).
func (v *View) Plan(ctx context.Context, id uuid.UUID) (Plan, error) {
	s, err := v.one(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	if s.Current == nil {
		return Plan{}, fmt.Errorf("geo set plan: %w", kernel.Refuse(CodeNotVerified, `"`+s.Name+`" has no verified version yet`))
	}
	u, err := v.collect(ctx)
	if err != nil {
		return Plan{}, err
	}
	ns, err := v.nodesOf(ctx, s, u)
	if err != nil {
		return Plan{}, err
	}
	ids := make([]uuid.UUID, 0, len(ns))
	for _, n := range ns {
		ids = append(ids, n.id)
	}
	nodeNames, err := v.nodes.Names(ctx, ids)
	if err != nil {
		return Plan{}, fmt.Errorf("node names: %w", err)
	}
	facts, err := v.nodes.Facts(ctx, ids)
	if err != nil {
		return Plan{}, fmt.Errorf("node facts: %w", err)
	}
	cur := routing.VersionRef{Version: s.Current.Version, Sha256: s.Current.Sha256, SizeBytes: s.Current.SizeBytes}
	out := Plan{Version: s.Current.Version, Nodes: []PlanNode{}, Breaks: []Break{}}
	for _, n := range ns {
		name, ok := nodeNames[n.id]
		if !ok {
			continue
		}
		files, err := v.sets.FilesOf(ctx, s, cur, u.chainTags(n.id, s.Name))
		if err != nil {
			return Plan{}, fmt.Errorf("files: %w", err)
		}
		send := missing(files, n.fact)
		dat := slices.ContainsFunc(send, func(f string) bool { return strings.HasSuffix(f, ".dat") })
		engines := facts[n.id].Engines
		p := PlanNode{ID: n.id, Name: name, FilesToSend: send, RestartsXray: dat && (engines == nil || slices.Contains(engines, "xray"))}
		if n.pin != nil {
			from := n.pin.Version
			p.From = &from
		}
		out.Nodes = append(out.Nodes, p)
	}
	slices.SortStableFunc(out.Nodes, func(a, b PlanNode) int { return names.Compare(a.Name, b.Name) })

	have := map[string]bool{}
	for _, t := range s.Current.TagNames() {
		have[t] = true
	}
	var order []string
	byEntry := map[string][]Use{}
	for _, x := range u.sites {
		if x.ref.Set != s.Name || have[x.ref.BaseTag] {
			continue
		}
		list, seen := byEntry[x.ref.Entry]
		if !seen {
			order = append(order, x.ref.Entry)
		}
		if !slices.ContainsFunc(list, func(w Use) bool { return w.Kind == x.owner.Kind && w.ID == x.owner.ID }) {
			list = append(list, x.owner)
		}
		byEntry[x.ref.Entry] = list
	}
	for _, e := range order {
		out.Breaks = append(out.Breaks, Break{Entry: e, Uses: byEntry[e]})
	}
	slices.SortStableFunc(out.Breaks, func(a, b Break) int { return names.Compare(a.Entry, b.Entry) })
	return out, nil
}

// compareUTF16 is Array.prototype.sort's default order: by UTF-16 code units.
func compareUTF16(a, b string) int {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
}

// Uses is where the rules name geo sets, read once for several nodes.
type Uses struct{ u uses }

// ReadUses reads where the rules name geo sets.
func (v *View) ReadUses(ctx context.Context) (Uses, error) {
	u, err := v.collect(ctx)
	return Uses{u: u}, err
}

// IntendedFile is a file a node's pins and rules call for.
type IntendedFile struct {
	Name       string    `json:"name"`
	Sha256     string    `json:"sha256"`
	Reader     string    `json:"reader"`
	SetID      uuid.UUID `json:"setId"`
	SetName    string    `json:"setName"`
	SetVersion string    `json:"setVersion"`
}

// Intended is the node DTO's geoIntended.
type Intended struct {
	Version string         `json:"version"`
	Files   []IntendedFile `json:"files"`
}

// NodeGeoManifest is the complete delivery projection behind NodeGeo. It is
// kept in routing/contract so provisioning can consume it without importing
// this HTTP view package.
func (v *View) NodeGeoManifest(ctx context.Context, node uuid.UUID, uses Uses) (*routing.GeoManifest, error) {
	u := uses.u
	named := map[string]bool{}
	for _, s := range u.sites {
		if slices.Contains(s.nodes, node) {
			named[s.ref.Set] = true
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	all, err := v.sets.ByNames(ctx, slices.Collect(maps.Keys(named)))
	if err != nil {
		return nil, fmt.Errorf("geo sets: %w", err)
	}
	known := make(map[string]routing.GeoSet, len(all))
	for _, s := range all {
		known[s.Name] = s
	}
	for name := range named {
		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("geo set %q is not available", name)
		}
	}
	refs := make([]routing.GeoManifestRef, 0, len(named))
	for name := range named {
		s, ok := known[name]
		if !ok {
			return nil, fmt.Errorf("geo set %q is not available", name)
		}
		ref, err := v.nodeVersion(ctx, s, node)
		if err != nil {
			return nil, err
		}
		if ref == nil {
			return nil, fmt.Errorf("geo set %q has no selected version", s.Name)
		}
		refs = append(refs, routing.GeoManifestRef{Set: s, Version: ref, ChainTags: u.chainTags(node, s.Name)})
	}
	manifest, err := routing.BuildGeoManifest(ctx, refs, func(ctx context.Context, ref routing.GeoManifestRef) ([]routing.GeoFile, error) {
		files, err := v.sets.FilesOf(ctx, ref.Set, *ref.Version, ref.ChainTags)
		if err != nil {
			return nil, fmt.Errorf("files: %w", err)
		}
		return files, nil
	})
	if err != nil {
		return nil, fmt.Errorf("geo manifest: %w", err)
	}
	return &manifest, nil
}

// NodeGeo is what a node's rules and pins call for, read without pinning; nil when
// its rules name no set (nodeGeoFor with pinMissing false, geo-push.ts:171-213).
func (v *View) NodeGeo(ctx context.Context, node uuid.UUID, uses Uses) (*Intended, error) {
	u := uses.u
	named := map[string]bool{}
	for _, s := range u.sites {
		if slices.Contains(s.nodes, node) {
			named[s.ref.Set] = true
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	all, err := v.sets.ByNames(ctx, slices.Collect(maps.Keys(named)))
	if err != nil {
		return nil, fmt.Errorf("geo sets: %w", err)
	}
	var files []routing.GeoFile
	for _, s := range all {
		ref, err := v.nodeVersion(ctx, s, node)
		if err != nil {
			return nil, err
		}
		if ref == nil {
			continue
		}
		f, err := v.sets.FilesOf(ctx, s, *ref, u.chainTags(node, s.Name))
		if err != nil {
			return nil, fmt.Errorf("files: %w", err)
		}
		files = append(files, f...)
	}
	slices.SortStableFunc(files, func(a, b routing.GeoFile) int { return names.Compare(a.Name, b.Name) })
	out := &Intended{Version: routing.GeoVersionOf(files), Files: make([]IntendedFile, 0, len(files))}
	for _, f := range files {
		out.Files = append(out.Files, IntendedFile{Name: f.Name, Sha256: f.Sha256, Reader: f.Reader, SetID: f.SetID, SetName: f.SetName, SetVersion: f.SetVersion})
	}
	return out, nil
}

// An editable rule list follows current immediately; ordinary geo files keep their rollout pin.
func (v *View) nodeVersion(ctx context.Context, s routing.GeoSet, node uuid.UUID) (*routing.VersionRef, error) {
	if !strings.HasPrefix(s.SourceType, "rule-") {
		pinned, err := v.pins.GeoPins(ctx, s.ID, []uuid.UUID{node})
		if err != nil {
			return nil, fmt.Errorf("pins: %w", err)
		}
		if p, ok := pinned[node]; ok {
			versions, err := v.sets.Versions(ctx, []uuid.UUID{p.VersionID})
			if err != nil {
				return nil, fmt.Errorf("pinned version: %w", err)
			}
			if version, ok := versions[p.VersionID]; ok {
				return &version, nil
			}
		}
	}
	if s.Current == nil {
		return nil, nil
	}
	return &routing.VersionRef{Version: s.Current.Version, Sha256: s.Current.Sha256, SizeBytes: s.Current.SizeBytes}, nil
}
