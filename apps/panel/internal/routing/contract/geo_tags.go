package contract

import (
	"maps"
	"slices"
)

// TagList exposes the same tag counts and attribute list as the agent-facing .dat index.
func (g *GeoIndex) TagList() []map[string]any {
	out := make([]map[string]any, 0, len(g.tags))
	for _, t := range g.tags {
		v := map[string]any{"name": t.code, "entries": t.entries}
		if g.kind == "geosite" {
			a := slices.Sorted(maps.Keys(t.attrs))
			if a == nil {
				a = []string{}
			}
			v["attrs"] = a
		}
		out = append(out, v)
	}
	return out
}
