package render

import (
	"errors"
	"math/rand/v2"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

type mihomoFrame struct {
	root               *mihomoValue
	routing            bool
	includeHiddenHosts bool
}

// Same insertion slots, order, and scalar values as templates.defaults.ts.
func builtinMihomoFrame() *mihomoFrame {
	// Build the ordered tree directly, without parsing YAML on the request path.
	group := &mihomoValue{kind: yaml.MappingNode, fields: []mihomoField{
		{"name", mhString("Auto")},
		{"type", mhString("url-test")},
		{"url", mhString("http://www.gstatic.com/generate_204")},
		{"interval", &mihomoValue{kind: yaml.ScalarNode, tag: "num", text: "300"}},
	}}
	root := &mihomoValue{kind: yaml.MappingNode, fields: []mihomoField{
		{"iceslab", &mihomoValue{kind: yaml.MappingNode, fields: []mihomoField{{"routing", mhString("preset")}}}},
		{"proxies", &mihomoValue{kind: yaml.ScalarNode, tag: "null", text: "null"}},
		{"proxy-groups", mhSeq(group)},
		{"rules", mhSeq(mhString("MATCH,Auto"))},
	}}
	return &mihomoFrame{root: root, routing: true}
}

func parseMihomoFrame(body string) (*mihomoFrame, error) {
	root, err := readMihomoYAML(body)
	if err != nil {
		return nil, err
	}
	if root.kind != yaml.MappingNode {
		return nil, errors.New("mihomo: expected a template mapping")
	}
	service := root.get("iceslab")
	if err := mhCheckService(service, "routing", "includeHiddenHosts"); err != nil {
		return nil, err
	}
	for _, k := range []string{"proxies", "proxy-groups", "rules"} {
		v := root.get(k)
		if v != nil && !v.is("null", "null") && v.kind != yaml.SequenceNode {
			return nil, errors.New("mihomo: expected a template sequence")
		}
	}
	for _, g := range root.get("proxy-groups").array() {
		name := g.get("name")
		if g.kind != yaml.MappingNode || name == nil || name.tag != "str" || strings.Contains(name.text, "\n") {
			return nil, errors.New("mihomo: expected a named proxy group")
		}
		for _, f := range g.fields {
			// Group scalar fields use standalone YAML.stringify(value) in Fastify.
			if f.value.kind == yaml.ScalarNode && (mhYAMLString(f.name) != f.name || strings.Contains(f.value.text, "\n") || strings.HasPrefix(f.value.text, "---") || strings.HasPrefix(f.value.text, "...")) {
				return nil, errors.New("mihomo: unsupported standalone proxy group scalar")
			}
		}
		for _, m := range g.get("proxies").array() {
			v := m.jsString()
			if strings.Contains(v, "\n") || strings.HasPrefix(v, "---") || strings.HasPrefix(v, "...") {
				return nil, errors.New("mihomo: unsupported standalone group member")
			}
		}
		if err := mhCheckService(g.get("iceslab"), "include-proxies", "select-random-proxy", "shuffle-proxies-order"); err != nil {
			return nil, err
		}
	}
	providers := root.get("proxy-providers")
	if providers != nil && !providers.is("null", "null") {
		if providers.kind != yaml.MappingNode {
			return nil, errors.New("mihomo: expected a proxy provider mapping")
		}
		for _, p := range providers.fields {
			if p.value.kind != yaml.MappingNode {
				return nil, errors.New("mihomo: expected a proxy provider")
			}
			if err := mhCheckService(p.value.get("iceslab"), "include-proxies"); err != nil {
				return nil, err
			}
		}
	}
	if root.containsShared {
		if err := mhCheckAliases(root); err != nil {
			return nil, err
		}
	}
	return &mihomoFrame{root: root, routing: service.get("routing").is("str", "preset"), includeHiddenHosts: service.get("includeHiddenHosts").is("bool", "true")}, nil
}

func mhCheckService(svc *mihomoValue, allowed ...string) error {
	if svc == nil {
		return nil
	}
	if svc.kind != yaml.MappingNode {
		return errors.New("mihomo: expected an iceslab mapping")
	}
	for _, f := range svc.fields {
		if !slices.Contains(allowed, f.name) {
			return errors.New("mihomo: unknown iceslab setting")
		}
		if f.name == "routing" {
			if !f.value.is("str", "preset") {
				return errors.New("mihomo: invalid routing mode")
			}
		} else if f.value.tag != "bool" {
			return errors.New("mihomo: expected a boolean iceslab setting")
		}
	}
	return nil
}

type mihomoGroup struct {
	source       *mihomoValue
	own, nodes   []string
	all, shuffle bool
}

func mhFrameGroups(src []*mihomoValue, names []string, nodeNames map[string]bool) ([]mihomoGroup, map[string]bool, string) {
	groups := make([]mihomoGroup, 0, len(src))
	dropped := make(map[string]bool)
	for _, source := range src {
		svc := source.get("iceslab")
		g := mihomoGroup{source: source}
		switch {
		case svc.get("include-proxies").is("bool", "false"):
		case svc.get("select-random-proxy").is("bool", "true"):
			if len(names) > 0 {
				i := rand.IntN(len(names))
				g.nodes = names[i : i+1]
			}
		default:
			g.all = true
			g.nodes = names
			g.shuffle = svc.get("shuffle-proxies-order").is("bool", "true")
		}
		for _, m := range source.get("proxies").array() {
			g.own = append(g.own, m.jsString())
		}
		fed := len(source.get("use").array()) > 0 || source.get("include-all").is("bool", "true") || source.get("include-all-proxies").is("bool", "true") || source.get("include-all-providers").is("bool", "true")
		if len(g.own)+len(g.nodes) == 0 && !fed {
			dropped[source.get("name").text] = true
		}
		groups = append(groups, g)
	}
	// Prune the common node list once and share it across all groups. Only a
	// group actually being written needs a private permutation for shuffle.
	available := names
	if slices.ContainsFunc(names, func(m string) bool { return dropped[m] }) {
		available = slices.DeleteFunc(slices.Clone(names), func(m string) bool { return dropped[m] })
	}
	kept := groups[:0]
	target := ""
	found := false
	for _, g := range groups {
		name := g.source.get("name").text
		if dropped[name] {
			continue
		}
		g.own = slices.DeleteFunc(g.own, func(m string) bool { return dropped[m] })
		if g.all {
			g.nodes = available
		} else if len(g.nodes) > 0 && dropped[g.nodes[0]] {
			g.nodes = nil
		}
		if !found && (len(g.nodes) > 0 || slices.ContainsFunc(g.own, func(m string) bool { return nodeNames[m] })) {
			target = name
			found = true
		}
		kept = append(kept, g)
	}
	return kept, dropped, target
}

func (g mihomoGroup) write(w *mhWriter, nodeNames map[string]bool) {
	lead := "  - "
	members := func() {
		if len(g.own)+len(g.nodes) == 0 {
			w.line(lead, "proxies: []")
			return
		}
		w.line(lead, "proxies:")
		for _, m := range g.own {
			if w.err != nil {
				return
			}
			if nodeNames[m] {
				w.line("      - ", mihomoString(m))
			} else {
				w.line("      - ", mhYAMLString(m))
			}
		}
		if g.shuffle {
			g.nodes = slices.Clone(g.nodes)
			rand.Shuffle(len(g.nodes), func(i, j int) { g.nodes[i], g.nodes[j] = g.nodes[j], g.nodes[i] })
		}
		for _, name := range g.nodes {
			if w.err != nil {
				return
			}
			w.line("      - ", mihomoString(name))
		}
	}
	for _, f := range g.source.fields {
		switch f.name {
		case "iceslab":
			continue
		case "proxies":
			members()
		default:
			w.scope(f.value)
			w.field(f, "    ", lead)
		}
		if w.err != nil {
			return
		}
		lead = "    "
	}
	if g.source.get("proxies") == nil {
		members()
	}
}

func mhRetarget(rule string, dropped map[string]bool) string {
	parts := strings.Split(rule, ",")
	i := len(parts) - 1
	if strings.TrimSpace(parts[i]) == "no-resolve" {
		i--
	}
	if i >= 1 && dropped[strings.TrimSpace(parts[i])] {
		parts[i] = "DIRECT"
	}
	return strings.Join(parts, ",")
}

func mhProviders(source *mihomoValue, proxies []string) (*mihomoValue, error) {
	out := &mihomoValue{kind: yaml.MappingNode}
	if source == nil {
		return out, nil
	}
	var payload *mihomoValue
	for _, entry := range source.fields {
		if entry.value.get("iceslab") == nil {
			out.fields = append(out.fields, entry)
			out.containsShared = out.containsShared || entry.value.containsShared
			continue
		}
		p := &mihomoValue{kind: yaml.MappingNode}
		fill := entry.value.get("iceslab").get("include-proxies").is("bool", "true")
		if fill && payload == nil {
			payload = mhSeq()
			if len(proxies) > 0 {
				var err error
				payload, err = readMihomoYAML(strings.Join(proxies, "\n"))
				if err != nil || payload.kind != yaml.SequenceNode {
					return nil, errors.New("mihomo: incompatible generated provider payload")
				}
			}
		}
		for _, f := range entry.value.fields {
			if f.name == "iceslab" {
				continue
			}
			if f.name == "payload" && fill {
				f.value = payload
			}
			p.fields = append(p.fields, f)
			p.containsShared = p.containsShared || f.value.containsShared
		}
		if fill && entry.value.get("payload") == nil {
			p.fields = append(p.fields, mihomoField{"payload", payload})
		}
		out.fields = append(out.fields, mihomoField{entry.name, p})
		out.containsShared = out.containsShared || p.containsShared
	}
	return out, nil
}

func (frame *mihomoFrame) render(opts ConfigOptions, proxies, names []string) (string, error) {
	root := frame.root
	nodeNames := make(map[string]bool, len(names))
	for _, name := range names {
		nodeNames[name] = true
	}
	groups, dropped, target := mhFrameGroups(root.get("proxy-groups").array(), names, nodeNames)
	rules := opts.EffectiveRules()
	fields := root.fields
	if root.get("proxies") == nil {
		fields = append(slices.Clone(fields), mihomoField{"proxies", nil})
	}
	var w mhWriter
	for _, f := range fields {
		if w.err != nil {
			return "", w.err
		}
		switch f.name {
		case "iceslab":
			if frame.routing {
				if root.get("geox-url") == nil && mihomoNeedsGeo(rules) {
					w.lines(mihomoGeoLines())
				}
				if root.get("dns") == nil {
					w.lines(mihomoDNS(opts))
				}
			}
		case "proxies":
			w.line("proxies:")
			if len(f.value.array()) > 0 {
				w.scope(f.value)
				w.emit(f.value, "  ", "  ")
			} else if len(proxies) == 0 {
				w.line("  []")
			}
			w.lines(proxies)
			w.line("")
		case "proxy-groups":
			w.line("proxy-groups:")
			if len(groups) == 0 {
				w.line("  []")
			}
			for _, g := range groups {
				g.write(&w, nodeNames)
				if w.err != nil {
					return "", w.err
				}
			}
			w.line("")
		case "proxy-providers":
			p, err := mhProviders(f.value, proxies)
			if err != nil {
				return "", err
			}
			w.scope(p)
			w.field(mihomoField{f.name, p}, "", "")
		case "rules":
			started := false
			ruleLine := func(line string) {
				if !started {
					w.line("rules:")
					started = true
				}
				w.line(line)
			}
			if frame.routing {
				for line := range mihomoRules(opts.Domains, rules, target) {
					ruleLine(line)
					if w.err != nil {
						return "", w.err
					}
				}
			}
			for _, r := range f.value.array() {
				ruleLine("  - " + mhRetarget(r.jsString(), dropped))
				if w.err != nil {
					return "", w.err
				}
			}
			if !started {
				w.line("rules: []")
			}
		default:
			w.scope(f.value)
			w.field(f, "", "")
		}
	}
	if w.err != nil {
		return "", w.err
	}
	return w.String(), nil
}
