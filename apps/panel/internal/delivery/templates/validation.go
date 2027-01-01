package templates

import (
	"encoding/json"
	"errors"
	"fmt"

	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"go.yaml.in/yaml/v3"
)

const maxBody = 256 * 1024

type invalidTemplate struct {
	message      string
	line, column int
}

func (e *invalidTemplate) Error() string {
	if e.line > 0 {
		return fmt.Sprintf("line %d: %s", e.line, e.message)
	}
	return e.message
}
func invalid(s string, line, col int) error { return &invalidTemplate{s, line, col} }
func isJSONType(t string) bool              { return t == "singbox" || t == "xray-json" || t == "xray-json-array" }

// JavaScript String.trim trims BOM in addition to Unicode whitespace.
func trim(v string) string {
	return strings.TrimFunc(v, func(r rune) bool {
		return r == '\ufeff' || strings.ContainsRune("\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000", r)
	})
}
func reserved(name string) bool { return strings.EqualFold(trim(name), "Default") }

func jsonLocation(s string, off int64) (int, int) {
	if off < 0 {
		off = 0
	}
	if off > int64(len(s)) {
		off = int64(len(s))
	}
	before := s[:off]
	p := strings.LastIndexByte(before, '\n')
	return 1 + strings.Count(before, "\n"), 1 + httpjson.UTF16Length(before[p+1:])
}

var jsonLine = regexp.MustCompile(`\(line ([0-9]+) column ([0-9]+)\)$`)

var yamlLine = regexp.MustCompile("^yaml: line ([0-9]+): (.*)$")

func yamlProblem(err error) error {
	text := strings.SplitN(err.Error(), "\n", 2)[0]
	if m := yamlLine.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1])
		return invalid("not valid YAML: "+m[2], n, 0)
	}
	return invalid("not valid YAML: "+strings.TrimPrefix(text, "yaml: "), 0, 0)
}
func pair(n *yaml.Node, k string) (*yaml.Node, *yaml.Node) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if v := n.Content[i]; v.Kind == yaml.ScalarNode && v.Value == k {
			return v, n.Content[i+1]
		}
	}
	return nil, nil
}
func uniqueKeys(n *yaml.Node) error {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.MappingNode {
		keys := map[scalarKey]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode {
				continue
			}
			key, comparable := resolvedKey(k)
			if !comparable {
				continue
			}
			if keys[key] {
				return invalid(fmt.Sprintf("not valid YAML: Map keys must be unique at line %d, column %d:", k.Line, k.Column), k.Line, k.Column)
			} else {
				keys[key] = true
			}
		}
	}
	for _, child := range n.Content {
		if e := uniqueKeys(child); e != nil {
			return e
		}
	}
	return nil
}
func serviceKey(root *yaml.Node, allowed []string) error {
	key, values := pair(root, "iceslab")
	if key == nil {
		return nil
	}
	if values.Kind != yaml.MappingNode {
		return invalid("iceslab: takes keys ("+strings.Join(allowed, ", ")+")", key.Line, 0)
	}
	for i := 0; i < len(values.Content); i += 2 {
		k, v := values.Content[i], values.Content[i+1]
		name := ""
		if k.Kind == yaml.ScalarNode {
			name = k.Value
		}
		if !slices.Contains(allowed, name) {
			return invalid("iceslab."+name+" is not a key the panel reads here; known: "+strings.Join(allowed, ", "), k.Line, k.Column)
		}
		if name == "routing" {
			if v.Kind != yaml.ScalarNode || v.Value != "preset" || v.ShortTag() != "!!str" {
				return invalid("iceslab.routing takes one value, \"preset\" (the routing preset in force)", v.Line, k.Column)
			}
		} else if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!bool" {
			return invalid("iceslab."+name+" is true or false", v.Line, k.Column)
		}
	}
	return nil
}
func validateBody(t, body string) error {
	if trim(body) == "" {
		return invalid("the template is empty", 0, 0)
	}
	if !utf8.ValidString(body) || httpjson.UTF16Length(body) > maxBody {
		return invalid("the template is larger than 256 KiB", 0, 0)
	}
	if isJSONType(t) && !json.Valid([]byte(body)) {
		message := httpjson.JSONParseMessage([]byte(body))
		line, col := 0, 0
		if m := jsonLine.FindStringSubmatch(message); m != nil {
			line, _ = strconv.Atoi(m[1])
			col, _ = strconv.Atoi(m[2])
		} else {
			// Fastify uses YAML source coordinates only when JSON.parse did
			// not supply a location. Valid YAML may still be invalid JSON.
			var loc yaml.Node
			if err := yaml.Unmarshal([]byte(body), &loc); err != nil {
				var v json.RawMessage
				var syntax *json.SyntaxError
				if e := json.Unmarshal([]byte(body), &v); errors.As(e, &syntax) {
					pos := syntax.Offset - 1
					if strings.Contains(e.Error(), "unexpected end") {
						pos = int64(len(body))
					}
					line, col = jsonLocation(body, pos)
				}
			}
		}
		first, _, _ := strings.Cut(message, "\n")
		return invalid("not valid JSON: "+first, line, col)
	}
	doc, e := templateDocument(body)
	if e != nil {
		var invalid *invalidTemplate
		if errors.As(e, &invalid) {
			return e
		}
		return yamlProblem(e)
	}
	if e = uniqueKeys(doc); e != nil {
		return e
	}
	var root *yaml.Node
	if len(doc.Content) > 0 {
		root = doc.Content[0]
	}
	if root == nil || root.Kind != yaml.MappingNode {
		msg := "the template is a config object at the top"
		if t == "xray-json-array" {
			msg = "the template is one config object, the frame of every element of the array"
		}
		line := 0
		if root != nil {
			line = root.Line
		}
		return invalid(msg, line, 0)
	}
	if e := serviceKey(root, []string{"routing", "includeHiddenHosts"}); e != nil {
		return e
	}
	if isJSONType(t) {
		return nil
	}
	if _, groups := pair(root, "proxy-groups"); groups != nil && groups.Kind == yaml.SequenceNode {
		for _, g := range groups.Content {
			if e := serviceKey(g, []string{"include-proxies", "select-random-proxy", "shuffle-proxies-order"}); e != nil {
				return e
			}
		}
	}
	if _, p := pair(root, "proxy-providers"); p != nil && p.Kind == yaml.MappingNode {
		for i := 1; i < len(p.Content); i += 2 {
			if e := serviceKey(p.Content[i], []string{"include-proxies"}); e != nil {
				return e
			}
		}
	}
	// Use the delivery parser for YAML frames after the more specific
	// service-key diagnostics. Slot-free legacy documents may still contain
	// unresolved aliases (see templateDocument).
	for _, key := range []string{"proxies", "proxy-groups", "rules", "proxy-providers"} {
		if k, _ := pair(root, key); k != nil {
			if _, err := render.ParseConfigFrame("mihomo", body); err != nil {
				return invalid("invalid YAML configuration frame: check proxies, proxy-groups, rules and proxy-providers", 0, 0)
			}
			break
		}
	}
	return nil
}

type draft struct {
	Type      *string `json:"type"`
	Name      string  `json:"name"`
	Body      string  `json:"body"`
	IsDefault bool    `json:"isDefault"`
}

func importDraft(body string, typ *string) (draft, error) {
	text := trim(body)
	if text == "" {
		return draft{}, invalid("the template is empty", 0, 0)
	}
	j := text[0] == '{' || text[0] == '['
	t := "mihomo"
	lang := "YAML"
	if j {
		t = "singbox"
		lang = "JSON"
	}
	if typ != nil {
		if j != isJSONType(*typ) {
			wanted := "YAML"
			if isJSONType(*typ) {
				wanted = "JSON"
			}
			return draft{}, invalid("a "+*typ+" template is "+wanted+", and this file is "+lang, 0, 0)
		}
		t = *typ
	} else if j {
		var frame map[string]json.RawMessage
		var outs []map[string]json.RawMessage
		if json.Unmarshal([]byte(body), &frame) == nil && json.Unmarshal(frame["outbounds"], &outs) == nil && len(outs) > 0 {
			recognized := true
			for _, o := range outs {
				if _, ok := o["type"]; !ok {
					recognized = false
				}
				if _, ok := o["protocol"]; ok {
					recognized = false
				}
			}
			if recognized {
				typ = &t
			}
		}
	}
	if e := validateBody(t, body); e != nil {
		return draft{}, e
	}
	return draft{Type: typ, Body: body}, nil
}
