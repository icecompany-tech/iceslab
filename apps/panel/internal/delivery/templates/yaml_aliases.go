package templates

import (
	"errors"
	"io"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The Fastify write path parses YAML nodes without resolving aliases. yaml.v3
// resolves alias targets when it builds a node. Retry that specific failure
// with dummy targets outside the original document. Only the original subtree
// is validated. The stored text is never rewritten and no alias is expanded.
var aliasName = regexp.MustCompile(`\*([A-Za-z0-9_-]+)`)

func yamlMarker(s, mark string) bool {
	return s == mark || strings.HasPrefix(s, mark+" ") || strings.HasPrefix(s, mark+"\t") || strings.HasPrefix(s, mark+"\r")
}
func templateDocument(body string) (*yaml.Node, error) {
	doc, err := oneDoc(body)
	var unbound *unboundYAMLAlias
	if !errors.As(err, &unbound) {
		return doc, err
	}
	lines := strings.Split(body, "\n")
	lines[0] = strings.TrimPrefix(lines[0], "\ufeff")
	pos := 0
	var wrapper strings.Builder
	for pos < len(lines) {
		line := lines[pos]
		if strings.HasPrefix(line, "%") || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") || strings.TrimSpace(line) == "" {
			wrapper.WriteString(line)
			wrapper.WriteByte('\n')
			pos++
			continue
		}
		break
	}
	extra := 2
	if pos < len(lines) && yamlMarker(lines[pos], "---") {
		wrapper.WriteString("---\n")
		tail := lines[pos][3:]
		if strings.TrimSpace(tail) == "" || strings.HasPrefix(strings.TrimSpace(tail), "#") {
			pos++
		} else {
			lines[pos] = "   " + tail
			extra++
		}
	}
	seen := map[string]bool{}
	wrapper.WriteString("anchors: [")
	for _, m := range aliasName.FindAllStringSubmatch(body, -1) {
		if seen[m[1]] {
			continue
		}
		if len(seen) > 0 {
			wrapper.WriteByte(',')
		}
		seen[m[1]] = true
		wrapper.WriteByte('&')
		wrapper.WriteString(m[1])
		wrapper.WriteString(" null")
	}
	wrapper.WriteString("]\nbody:\n")
	boundary := false
	for i := pos; i < len(lines); i++ {
		line := lines[i]
		if yamlMarker(line, "---") || yamlMarker(line, "...") {
			boundary = true
		}
		if !boundary {
			wrapper.WriteString("  ")
		}
		wrapper.WriteString(line)
		if i+1 < len(lines) {
			wrapper.WriteByte('\n')
		}
	}
	wrapped, e := oneDoc(wrapper.String())
	if e != nil {
		return nil, e
	}
	if len(wrapped.Content) != 1 {
		return nil, err
	}
	_, root := pair(wrapped.Content[0], "body")
	if root == nil {
		return nil, err
	}
	resetNodePosition(root, extra)
	wrapped.Content = []*yaml.Node{root}
	return wrapped, nil
}
func resetNodePosition(n *yaml.Node, extra int) {
	n.Line -= extra
	n.Column -= 2
	for _, ch := range n.Content {
		resetNodePosition(ch, extra)
	}
}

// The validator returns only editor diagnostics. Retain the special alias
// diagnostic until the second parse can supply placeholders.
type unboundYAMLAlias struct{ detail string }

func (e *unboundYAMLAlias) Error() string { return e.detail }

func documentSyntaxError(e error) error {
	if strings.HasPrefix(e.Error(), "yaml: unknown anchor '") {
		return &unboundYAMLAlias{detail: e.Error()}
	}
	return yamlProblem(e)
}
func oneDoc(body string) (*yaml.Node, error) {
	dec := yaml.NewDecoder(strings.NewReader(body))
	var doc yaml.Node
	if e := dec.Decode(&doc); e != nil && !errors.Is(e, io.EOF) {
		return nil, documentSyntaxError(e)
	}
	var extra yaml.Node
	if e := dec.Decode(&extra); e == nil {
		return nil, invalid("not valid YAML: Source contains multiple documents; please use YAML.parseAllDocuments()", extra.Line, extra.Column)
	} else if !errors.Is(e, io.EOF) {
		return nil, documentSyntaxError(e)
	}
	return &doc, nil
}
