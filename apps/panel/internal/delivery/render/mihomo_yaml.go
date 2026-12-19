package render

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The JavaScript builder reads YAML 1.2 as data, discards comments and styles,
// then writes the keys in Object.keys order. Go maps and yaml.Marshal discard
// that order or choose different scalar types/quoting.
type mihomoValue struct {
	kind           yaml.Kind
	tag            string
	text           string
	fields         []mihomoField
	items          []*mihomoValue
	shared         bool
	containsShared bool
}
type mihomoField struct {
	name  string
	value *mihomoValue
}

func mhString(s string) *mihomoValue { return &mihomoValue{kind: yaml.ScalarNode, tag: "str", text: s} }
func mhSeq(items ...*mihomoValue) *mihomoValue {
	return &mihomoValue{kind: yaml.SequenceNode, items: items}
}

func (v *mihomoValue) get(key string) *mihomoValue {
	if v != nil {
		for _, f := range v.fields {
			if f.name == key {
				return f.value
			}
		}
	}
	return nil
}
func (v *mihomoValue) is(tag, text string) bool {
	return v != nil && v.kind == yaml.ScalarNode && v.tag == tag && v.text == text
}
func (v *mihomoValue) array() []*mihomoValue {
	if v == nil {
		return nil
	}
	return v.items
}

var mihomoVersionDirective = regexp.MustCompile(`^%YAML[ \t]+1\.2(?:[ \t]+#.*)?[ \t]*$`)

func readMihomoYAML(body string) (*mihomoValue, error) {
	// The Go parser checks for version 1.1 before it exposes the syntax tree.
	// Translate just the directive token; scalar resolution below remains 1.2.
	body = strings.TrimPrefix(body, "\uFEFF")
	if strings.Contains(body, "%") {
		body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
		lines := strings.Split(body, "\n")
		changed := false
		for i, line := range lines {
			if !strings.HasPrefix(line, "%") {
				continue
			}
			if !mihomoVersionDirective.MatchString(line) {
				return nil, errors.New("mihomo: unsupported YAML directive")
			}
			lines[i] = strings.Replace(line, "1.2", "1.1", 1)
			changed = true
		}
		if changed {
			body = strings.Join(lines, "\n")
		}
	}
	d := yaml.NewDecoder(strings.NewReader(body))
	var doc, extra yaml.Node
	if err := d.Decode(&doc); err != nil || len(doc.Content) != 1 {
		return nil, errors.New("mihomo: invalid YAML document")
	}
	if err := d.Decode(&extra); err != io.EOF {
		return nil, errors.New("mihomo: expected one YAML document")
	}
	r := mhYAMLReader{anchors: make(map[*yaml.Node]*mihomoValue), uses: make(map[*yaml.Node]int), remaining: mihomoOutputLimit}
	v, err := r.read(doc.Content[0], 0)
	if err == nil && r.hasShared {
		v.markShared()
	}
	return v, err
}

type mhYAMLReader struct {
	anchors   map[*yaml.Node]*mihomoValue
	uses      map[*yaml.Node]int
	remaining int
	hasShared bool
}

// Nested alias expansion has a separate, data-dependent limit in the JS parser.
// Until both expansions have the same accounting, accept only direct aliases.
// The extra budget includes collection entries even when their scalar is empty.
func (r *mhYAMLReader) chargeAlias(n *yaml.Node) error {
	r.remaining -= len(n.Value) + 32
	if n.Kind == yaml.AliasNode || r.remaining < 0 {
		return errors.New("mihomo: unsupported nested or excessive YAML alias expansion")
	}
	for _, c := range n.Content {
		if err := r.chargeAlias(c); err != nil {
			return err
		}
	}
	return nil
}

func (r *mhYAMLReader) read(n *yaml.Node, depth int) (*mihomoValue, error) {
	if depth > 128 {
		return nil, errors.New("mihomo: unsupported YAML nesting")
	}
	if n.Style&yaml.TaggedStyle != 0 {
		switch {
		case n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str":
		case n.Kind == yaml.SequenceNode && n.ShortTag() == "!!seq":
		case n.Kind == yaml.MappingNode && n.ShortTag() == "!!map":
		default:
			return nil, errors.New("mihomo: unsupported explicit YAML tag")
		}
	}
	if n.Kind == yaml.AliasNode {
		v := r.anchors[n.Alias]
		if v == nil {
			return nil, errors.New("mihomo: unresolved or cyclic YAML alias")
		}
		r.uses[n.Alias]++
		if r.uses[n.Alias] >= 100 {
			return nil, errors.New("mihomo: excessive YAML aliases")
		}
		if err := r.chargeAlias(n.Alias); err != nil {
			return nil, err
		}
		if v.kind != yaml.ScalarNode {
			v.shared = true
			r.hasShared = true
		}
		return v, nil
	}
	v := &mihomoValue{kind: n.Kind}
	switch n.Kind {
	case yaml.ScalarNode:
		scalar, err := mhScalar(n)
		if err != nil {
			return nil, err
		}
		v = scalar
	case yaml.SequenceNode:
		for _, item := range n.Content {
			x, err := r.read(item, depth+1)
			if err != nil {
				return nil, err
			}
			v.items = append(v.items, x)
		}
	case yaml.MappingNode:
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			k, err := r.read(n.Content[i], depth+1)
			if err != nil || k.kind != yaml.ScalarNode {
				return nil, errors.New("mihomo: unsupported YAML key")
			}
			key := k.jsString()
			if k.tag == "null" {
				key = ""
			}
			if len(mhYAMLString(key)) > 1024 || strings.Contains(key, "\n") || seen[key] || (depth == 0 && strings.HasPrefix(key, "...")) || (depth == 0 && strings.HasPrefix(key, "---")) {
				return nil, errors.New("mihomo: unsupported or duplicate YAML key")
			}
			seen[key] = true
			x, err := r.read(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			v.fields = append(v.fields, mihomoField{key, x})
		}
		// Integer index properties precede other keys in a JavaScript object.
		slices.SortStableFunc(v.fields, func(a, b mihomoField) int {
			x, y := frameKeyIndex(a.name), frameKeyIndex(b.name)
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
			return 0
		})
	case yaml.DocumentNode, yaml.AliasNode:
		return nil, errors.New("mihomo: unsupported YAML node")
	default:
		return nil, errors.New("mihomo: unknown YAML node")
	}
	if n.Anchor != "" {
		r.anchors[n] = v
	}
	return v, nil
}

func mhScalar(n *yaml.Node) (*mihomoValue, error) {
	s := n.Value
	v := mhString(s)
	// The node's implicit Go tag may be from YAML 1.1 (0777, 1_000,
	// timestamps). Decide implicit types with the same YAML 1.2 core grammar
	// as the reference. Quoted and block scalars always stay strings.
	if n.Style == 0 && (s == "" || mihomoScalarType.MatchString(s)) {
		switch strings.ToLower(s) {
		case "", "~", "null":
			v.tag, v.text = "null", "null"
		case "true", "false":
			v.tag, v.text = "bool", strings.ToLower(s)
		case ".inf", "+.inf":
			v.tag, v.text = "num", ".inf"
		case "-.inf":
			v.tag, v.text = "num", "-.inf"
		case ".nan":
			v.tag, v.text = "num", ".nan"
		default:
			var f float64
			if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0o") {
				n, ok := new(big.Int).SetString(s, 0)
				if !ok {
					return nil, errors.New("mihomo: invalid YAML integer")
				}
				f, _ = n.Float64()
			} else {
				var err error
				f, err = strconv.ParseFloat(s, 64)
				if err != nil && !math.IsInf(f, 0) {
					return nil, errors.New("mihomo: invalid YAML number")
				}
			}
			v.tag = "num"
			switch {
			case math.IsInf(f, 1):
				v.text = ".inf"
			case math.IsInf(f, -1):
				v.text = "-.inf"
			case f == 0 && math.Signbit(f):
				v.text = "-0"
			default:
				b, _ := json.Marshal(f)
				v.text = string(b)
			}
		}
	} else if strings.IndexFunc(s, func(r rune) bool { return (r < 32 && r != '\n') || r >= 127 && r <= 159 }) >= 0 ||
		strings.Contains(s, "\n") && (strings.Contains(s, " \n") || strings.HasSuffix(s, " ") || strings.HasSuffix(s, "\n\n") || strings.TrimSpace(s) == "") {
		return nil, errors.New("mihomo: unsupported YAML scalar whitespace")
	}
	return v, nil
}

// All inputs here have passed mhScalar, or are generated subscription names.
func mhYAMLString(s string) string {
	if s == "" {
		return "\"\""
	}
	return mihomoDescription(s)
}

func (v *mihomoValue) inline() bool {
	return v.kind == yaml.ScalarNode || len(v.fields)+len(v.items) == 0
}

// The limit matches saved sing-box frames. Check each line before writing it;
// output amplification from groups and providers is not bounded by input size.
const mihomoOutputLimit = 32 << 20

type mhWriter struct {
	strings.Builder
	err     error
	anchors map[*mihomoValue]*mhAnchor
}

func (w *mhWriter) line(parts ...string) {
	if w.err != nil {
		return
	}
	remaining := mihomoOutputLimit - w.Len() - 1
	for _, s := range parts {
		if len(s) > remaining {
			w.err = errors.New("mihomo: rendered template exceeds size limit")
			return
		}
		remaining -= len(s)
	}
	for _, s := range parts {
		w.WriteString(s)
	}
	w.WriteByte('\n')
}
func (w *mhWriter) lines(rows []string) {
	for _, s := range rows {
		w.line(s)
		if w.err != nil {
			return
		}
	}
}

func (w *mhWriter) emit(v *mihomoValue, indent, lead string) {
	if w.err != nil {
		return
	}
	if a := w.anchors[v]; a != nil && a.label != "" {
		if a.written {
			w.line(lead, "*", a.label)
			return
		}
		a.written = true
		if v.inline() {
			lead += "&" + a.label + " "
		} else {
			w.line(lead, "&", a.label)
			lead = indent
		}
	}
	switch v.kind {
	case yaml.MappingNode:
		if len(v.fields) == 0 {
			w.line(lead, "{}")
		}
		for _, f := range v.fields {
			w.field(f, indent, lead)
			if w.err != nil {
				return
			}
			lead = indent
		}
	case yaml.SequenceNode:
		if len(v.items) == 0 {
			w.line(lead, "[]")
		}
		for _, item := range v.items {
			w.emit(item, indent+"  ", lead+"- ")
			if w.err != nil {
				return
			}
			lead = indent
		}
	case yaml.DocumentNode, yaml.AliasNode:
		w.err = errors.New("mihomo: unsupported YAML node")
	case yaml.ScalarNode:
		if v.tag != "str" {
			w.line(lead, v.text)
			return
		}
		if !strings.Contains(v.text, "\n") {
			w.line(lead, mhYAMLString(v.text))
			return
		}
		head := "|"
		if strings.HasPrefix(strings.TrimLeft(v.text, "\n"), " ") {
			head += "2"
		}
		if !strings.HasSuffix(v.text, "\n") {
			head += "-"
		}
		w.line(lead, head)
		for line := range strings.SplitSeq(strings.TrimSuffix(v.text, "\n"), "\n") {
			if w.err != nil {
				return
			}
			if line == "" {
				w.line("")
			} else {
				w.line(indent, line)
			}
		}
	}
}

func (w *mhWriter) field(f mihomoField, indent, lead string) {
	key := lead + mhYAMLString(f.name) + ":"
	a := w.anchors[f.value]
	if f.value.inline() || (a != nil && a.label != "") {
		w.emit(f.value, indent+"  ", key+" ")
		return
	}
	w.line(key)
	w.emit(f.value, indent+"  ", indent+"  ")
}

func (v *mihomoValue) jsString() string {
	switch v.kind {
	case yaml.MappingNode:
		return "[object Object]"
	case yaml.SequenceNode:
		parts := make([]string, len(v.items))
		for i, item := range v.items {
			if !item.is("null", "null") {
				parts[i] = item.jsString()
			}
		}
		return strings.Join(parts, ",")
	case yaml.DocumentNode, yaml.AliasNode:
		return "" // Rejected by the reader.
	case yaml.ScalarNode:
		// Convert the scalar below.
	}
	if v.tag == "num" {
		switch v.text {
		case "-0":
			return "0"
		case ".inf":
			return "Infinity"
		case "-.inf":
			return "-Infinity"
		case ".nan":
			return "NaN"
		}
	}
	return v.text
}
