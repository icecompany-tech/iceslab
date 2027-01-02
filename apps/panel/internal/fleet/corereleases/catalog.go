// Package corereleases owns the operator catalog for installing a node's cores.
package corereleases

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

//go:embed resources.json
var data []byte

type obj = map[string]any
type inventoryRow struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Purpose      string          `json:"purpose"`
	Delivery     string          `json:"delivery"`
	Versions     []string        `json:"versions"`
	Arches       []string        `json:"arches"`
	Sources      []string        `json:"sources"`
	Adapter      string          `json:"adapter"`
	Source       string          `json:"source"`
	NodeCount    int             `json:"nodeCount"`
	Capabilities map[string]bool `json:"capabilities"`
}
type release struct {
	Version, Tag, Repo string
	Assets             map[string]struct {
		File string
		Sha  string `json:"sha256"`
	}
}
type component struct {
	Pinned, Ceiling string
	KnownBad        []struct{ From, Before string }
	Releases        []release
}
type resources struct {
	Inventory map[string][]inventoryRow
	Recipes   map[string]json.RawMessage
	Manifest  map[string]component
}

// RecipeDetail returns the immutable install recipe contract for an engine.
// The returned bytes are copied so callers cannot mutate the embedded catalog.
func RecipeDetail(engine string) (json.RawMessage, bool) {
	b, ok := static.Recipes[engine]
	if !ok {
		return nil, false
	}
	return append(json.RawMessage(nil), b...), true
}

//nolint:gochecknoglobals // Immutable manifest decoded once from the embedded versioned resource.
var static = func() resources {
	var r resources
	if json.Unmarshal(data, &r) != nil {
		panic("invalid embedded core catalog")
	}
	return r
}()

type failure struct {
	status int
	code   string
	field  *string
}

func (f *failure) Error() string         { return f.code }
func invalid(path string) error          { return &failure{400, "INVALID_RELEASE", &path} }
func deny(status int, code string) error { return &failure{status, code, nil} }
func kind(engine string) string {
	switch engine {
	case "mieru":
		return "mita"
	case "mtproto":
		return "mtg"
	default:
		return engine
	}
}
func managed(s string) bool { return s == "xray" || s == "singbox" || s == "mieru" || s == "mtproto" }

type policySummary struct{ Recommended, Repository *string }
type entry struct {
	ID, Name, Adapter, Source string
	Repository                *string
}
type inventoryNode struct {
	Protocol string
	Singbox  bool
	Intended []string
	Versions json.RawMessage
	Recipes  json.RawMessage
}
type inventoryInput struct {
	Entries  []entry
	Policies map[string]policySummary
	Label    *string
	Hysteria *struct {
		Label      string
		Repository *string
		Manifest   []obj
	}
	Nodes []inventoryNode
}

func counts(nodes []inventoryNode) (map[string]int, error) {
	counts := map[string]int{}
	for _, n := range nodes {
		engines := n.Intended
		if len(engines) == 0 {
			e := n.Protocol
			switch e {
			case "none":
				e = ""
			case "shadowsocks":
				e = "xray"
			case "tuic", "anytls", "shadowtls":
				e = "singbox"
			}
			engines = []string{e}
			if n.Singbox {
				engines = append(engines, "singbox")
			}
		}
		var versions obj
		_ = json.Unmarshal(n.Versions, &versions)
		var recipes map[string]struct {
			Revision int
			Recipe   map[string]any
		}
		if len(n.Recipes) > 0 && json.Unmarshal(n.Recipes, &recipes) != nil {
			return nil, invalid("")
		}
		for k, r := range recipes {
			if _, ok := static.Recipes[k]; !ok {
				return nil, invalid(k)
			}
			if r.Revision < 1 {
				return nil, invalid(k + ".revision")
			}
		}
		if r := recipes["tproxy-server"].Recipe; r != nil {
			if r["engine"] != "tproxy-server" {
				return nil, deny(409, "RECIPE_INVALID")
			}
			counts["tproxy-server"]++
		}
		for _, r := range static.Inventory["en"] {
			if r.ID == "tproxy-server" || !slices.Contains(engines, r.ID) {
				continue
			}
			k := r.ID
			if managed(k) {
				if v, ok := versions[kind(k)].(string); ok {
					if p, _, yes := strings.Cut(v, "@"); yes {
						k = p
					}
				}
			}
			counts[k]++
		}
	}
	return counts, nil
}
func textOr(a *string, fallback string) string {
	if a == nil {
		return fallback
	}
	return *a
}
func entryRow(lang string, e entry, p policySummary, n int) (inventoryRow, error) {
	for _, r := range static.Inventory[lang] {
		if r.ID != e.Adapter {
			continue
		}
		r.ID = e.ID
		r.Name = e.Name
		r.Adapter = e.Adapter
		r.Source = e.Source
		r.NodeCount = n
		r.Capabilities = map[string]bool{"versions": true, "github": e.Source == "github", "upload": e.Source == "custom"}
		r.Versions = []string{}
		if p.Recommended != nil && *p.Recommended != "" {
			r.Versions = []string{*p.Recommended}
		}
		r.Sources = []string{}
		if repo := textOr(p.Repository, textOr(e.Repository, "")); repo != "" {
			r.Sources = []string{repo}
		}
		return r, nil
	}
	return inventoryRow{}, errors.New("unknown catalog adapter")
}
func buildInventory(in inventoryInput, lang string) ([]inventoryRow, error) {
	nodes, e := counts(in.Nodes)
	if e != nil {
		return nil, e
	}
	out := make([]inventoryRow, 0, len(static.Inventory[lang])+len(in.Entries))
	for _, r := range static.Inventory[lang] {
		r.Adapter, r.Source, r.NodeCount = r.ID, "builtin", nodes[r.ID]
		m := managed(r.ID)
		hy := r.ID == "hysteria"
		r.Capabilities = map[string]bool{"versions": m || hy, "github": m || hy, "upload": hy}
		if _, ok := static.Recipes[r.ID]; ok {
			r.Capabilities["recipe"] = true
		}
		if m {
			p := in.Policies[r.ID]
			if p.Repository != nil && *p.Repository != "" {
				r.Sources = []string{*p.Repository}
			}
			if p.Recommended != nil && *p.Recommended != "" {
				r.Versions = []string{*p.Recommended}
			}
		}
		if hy && in.Label != nil && *in.Label != "" {
			r.Versions = []string{*in.Label}
			hy := in.Hysteria
			if hy != nil && !slices.ContainsFunc(static.Manifest["hysteria"].Releases, func(b release) bool { return b.Version == *in.Label }) {
				r.Arches = []string{}
				for _, a := range hy.Manifest {
					arch, ok := a["arch"].(string)
					if !ok {
						return nil, invalid("manifest")
					}
					if !slices.Contains(r.Arches, arch) {
						r.Arches = append(r.Arches, arch)
					}
				}
				fallback := "Своя сборка"
				if lang == "en" {
					fallback = "Custom build"
				}
				r.Sources = []string{textOr(hy.Repository, fallback)}
			}
		}
		out = append(out, r)
	}
	for _, v := range in.Entries {
		r, e := entryRow(lang, v, in.Policies[v.ID], nodes[v.ID])
		if e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, nil
}
func storedProblem(which string) error { return fmt.Errorf("invalid stored %s", which) }
