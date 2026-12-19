package snapshot

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"unicode/utf8"
)

type requestPolicyLine struct {
	Kind           string `json:"kind"`
	DefaultFormat  string `json:"defaultFormat"`
	Rules          int    `json:"rules"`
	Templates      int    `json:"templates"`
	Names          *int   `json:"templateNames,omitempty"`
	ExtraTemplates *int   `json:"extraTemplates,omitempty"`
	RoutingParts   int    `json:"routingParts,omitempty"`
}

type requestTemplateNameLine struct {
	Kind string  `json:"kind"`
	Type string  `json:"type"`
	Name *string `json:"name"`
}

type requestRuleLine struct {
	Kind string `json:"kind"`
	RequestRule
}

// Base64 chunks split UTF-8 safely even when a byte boundary bisects a rune.
// Nothing inside an active frame is interpolated into a record delimiter.
type requestTemplateLine struct {
	Kind        string `json:"kind"`
	Type        string `json:"type"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Unavailable bool   `json:"unavailable,omitempty"`
	Part        int    `json:"part"`
	Parts       int    `json:"parts"`
	Data        []byte `json:"data,omitempty"`
}

const maxCustomRulesBytes = 16 << 20

type requestRoutingPart struct {
	Kind string `json:"kind"`
	Part int    `json:"part"`
	Data []byte `json:"data"`
}

func writeRequestPolicy(enc *json.Encoder, full *FullSettings) error {
	p := full.RequestPolicy
	if p == nil {
		return nil
	}
	h := requestPolicyLine{Kind: "requestPolicy", DefaultFormat: p.DefaultFormat, Rules: len(p.Rules)}
	extra := 0
	for typ, group := range p.Templates {
		switch typ {
		case "singbox", "mihomo":
			h.Templates += len(group)
		default:
			for name := range group {
				key := TemplateKey{Type: typ, Name: name}
				if _, known := p.TemplateNames[key]; !key.validNameRecord() || !known || !p.ExtendedFrames {
					return fmt.Errorf("%w: invalid additional template", ErrBroken)
				}
			}
			extra += len(group)
		}
	}
	if p.TemplateNames != nil {
		n := len(p.TemplateNames)
		h.Names = &n
	}
	var routeData []byte
	if p.ExtendedFrames {
		if h.Names == nil || *h.Names != extra {
			return fmt.Errorf("%w: incomplete additional template inventory", ErrBroken)
		}
		h.ExtraTemplates = &extra
		if len(full.CustomRules) > 0 {
			if full.XrayRulesUnavailable {
				return fmt.Errorf("%w: contradictory routing state", ErrBroken)
			}
			// Encoding the already validated objects as raw bytes preserves the
			// database's field order and avoids HTML-escaping a large rule list.
			var data bytes.Buffer
			e := json.NewEncoder(&data)
			e.SetEscapeHTML(false)
			if err := e.Encode(full.CustomRules); err != nil {
				return fmt.Errorf("encode custom routing rules: %w", err)
			}
			returned := bytes.TrimSuffix(data.Bytes(), []byte{'\n'})
			if len(returned) > maxCustomRulesBytes || !validCustomRules(full.CustomRules) {
				return fmt.Errorf("%w: invalid routing payload", ErrBroken)
			}
			routeData = returned
			h.RoutingParts = (len(routeData) + configChunkSize - 1) / configChunkSize
		}
	}
	if err := enc.Encode(h); err != nil {
		return fmt.Errorf("encode request policy header: %w", err)
	}
	for _, rule := range p.Rules {
		if err := enc.Encode(requestRuleLine{"requestRule", rule}); err != nil {
			return fmt.Errorf("encode request rule: %w", err)
		}
	}
	writeTemplates := func(extended bool) error {
		for _, typ := range slices.Sorted(maps.Keys(p.Templates)) {
			basic := typ == "singbox" || typ == "mihomo"
			if basic == extended {
				continue
			}
			group := p.Templates[typ]
			for _, name := range slices.Sorted(maps.Keys(group)) {
				t := group[name]
				if t.Type != typ || t.Name != name || t.ID == "" {
					return fmt.Errorf("%w: invalid active template identity", ErrBroken)
				}
				var body []byte
				missing := t.Unavailable || !templateFits(t.Body)
				if !missing {
					body = []byte(t.Body)
				}
				parts := max(1, (len(body)+configChunkSize-1)/configChunkSize)
				kind := "requestTemplate"
				if extended {
					kind = "requestTemplateExtra"
				}
				rec := requestTemplateLine{Kind: kind, Type: typ, Name: name, ID: t.ID, Parts: parts, Unavailable: missing}
				for part := 1; part <= parts; part++ {
					n := min(len(body), configChunkSize)
					rec.Part, rec.Data = part, body[:n]
					if err := enc.Encode(rec); err != nil {
						return fmt.Errorf("encode request template part %d: %w", part, err)
					}
					body = body[n:]
				}
			}
		}
		return nil
	}
	if err := writeTemplates(false); err != nil {
		return err
	}
	// Older readers skip the new kind only after all expected frame chunks.
	names := slices.SortedFunc(maps.Keys(p.TemplateNames), func(a, b TemplateKey) int {
		if order := cmp.Compare(a.Type, b.Type); order != 0 {
			return order
		}
		return cmp.Compare(a.Name, b.Name)
	})
	for _, key := range names {
		if !key.validNameRecord() {
			return fmt.Errorf("%w: invalid template name record", ErrBroken)
		}
		if err := enc.Encode(requestTemplateNameLine{Kind: "requestTemplateName", Type: key.Type, Name: &key.Name}); err != nil {
			return fmt.Errorf("encode request template name: %w", err)
		}
	}
	if err := writeTemplates(true); err != nil {
		return err
	}
	for part := 1; part <= h.RoutingParts; part++ {
		n := min(len(routeData), configChunkSize)
		if err := enc.Encode(requestRoutingPart{"requestRoutingPart", part, routeData[:n]}); err != nil {
			return fmt.Errorf("encode request routing part %d: %w", part, err)
		}
		routeData = routeData[n:]
	}
	return nil
}

type requestPolicyReader struct {
	rules, templates, names, extras, routing int // remaining, counted by completed records
	part, parts                              int
	current                                  RequestTemplate
	data                                     []byte
}

func (r *requestPolicyReader) nextKind() string {
	if r.rules > 0 {
		return "requestRule"
	}
	if r.templates > 0 {
		return "requestTemplate"
	}
	if r.names > 0 {
		return "requestTemplateName"
	}
	if r.extras > 0 {
		return "requestTemplateExtra"
	}
	if r.routing > 0 {
		return "requestRoutingPart"
	}
	return ""
}

func (r *requestPolicyReader) read(kind string, line []byte, full *FullSettings) error {
	bad := func() error { return fmt.Errorf("%w: invalid request policy record", ErrBroken) }
	if full == nil {
		return bad()
	}
	p := full.RequestPolicy
	switch kind {
	case "requestPolicy":
		var h requestPolicyLine
		if json.Unmarshal(line, &h) != nil || p != nil || h.Rules < 0 || h.Templates < 0 || (h.Names != nil && *h.Names < 0) || h.DefaultFormat == "" {
			return bad()
		}
		if h.ExtraTemplates != nil {
			if h.Names == nil || *h.ExtraTemplates < 0 || *h.ExtraTemplates != *h.Names {
				return bad()
			}
			r.extras = *h.ExtraTemplates
		}
		if h.RoutingParts < 0 || h.RoutingParts > (maxCustomRulesBytes+configChunkSize-1)/configChunkSize || h.RoutingParts > 0 && (h.ExtraTemplates == nil || full.XrayRulesUnavailable) {
			return bad()
		}
		r.routing = h.RoutingParts
		full.RequestPolicy = &RequestPolicy{ExtendedFrames: h.ExtraTemplates != nil, DefaultFormat: h.DefaultFormat, Rules: []RequestRule{}, Templates: map[string]map[string]RequestTemplate{}}
		r.rules, r.templates = h.Rules, h.Templates
		if h.Names != nil {
			full.RequestPolicy.TemplateNames = make(map[TemplateKey]struct{})
			r.names = *h.Names
		}
	case "requestRule":
		var row requestRuleLine
		if p == nil || r.rules <= 0 || json.Unmarshal(line, &row) != nil || row.ID == "" || len(row.Pattern) > 8192 || (row.Unavailable && row.Pattern != "") {
			return bad()
		}
		p.Rules = append(p.Rules, row.RequestRule)
		r.rules--
	case "requestTemplate", "requestTemplateExtra":
		extended := kind == "requestTemplateExtra"
		remaining := &r.templates
		if extended {
			remaining = &r.extras
		}
		var row requestTemplateLine
		if p == nil || kind != r.nextKind() || *remaining <= 0 || json.Unmarshal(line, &row) != nil {
			return bad()
		}
		if extended {
			key := TemplateKey{Type: row.Type, Name: row.Name}
			if _, ok := p.TemplateNames[key]; !ok || !key.validNameRecord() {
				return bad()
			}
		} else if row.Type != "singbox" && row.Type != "mihomo" {
			return bad()
		}
		if row.ID == "" || utf8.RuneCountInString(row.Name) > 64 ||
			row.Parts < 1 || row.Parts > (maxTemplateBytes+configChunkSize-1)/configChunkSize || row.Part != r.part+1 || row.Part > row.Parts ||
			len(row.Data) > configChunkSize || (row.Part < row.Parts && len(row.Data) != configChunkSize) ||
			(row.Parts > 1 && len(row.Data) == 0) || (row.Unavailable && (row.Parts != 1 || len(row.Data) != 0)) {
			return bad()
		}
		if r.part == 0 {
			if _, exists := p.Templates[row.Type][row.Name]; exists {
				return bad()
			}
			r.current = RequestTemplate{ID: row.ID, Type: row.Type, Name: row.Name, Unavailable: row.Unavailable}
			r.parts = row.Parts
		} else if row.ID != r.current.ID || row.Type != r.current.Type || row.Name != r.current.Name || row.Unavailable != r.current.Unavailable || row.Parts != r.parts {
			return bad()
		}
		r.part = row.Part
		r.data = append(r.data, row.Data...)
		if r.part == r.parts {
			if !utf8.Valid(r.data) {
				return bad()
			}
			r.current.Body = string(r.data)
			if !templateFits(r.current.Body) {
				return bad()
			}
			if p.Templates[row.Type] == nil {
				p.Templates[row.Type] = map[string]RequestTemplate{}
			}
			p.Templates[row.Type][row.Name] = r.current
			(*remaining)--
			r.current, r.part, r.parts, r.data = RequestTemplate{}, 0, 0, nil
		}
	case "requestRoutingPart":
		var row requestRoutingPart
		if p == nil || kind != r.nextKind() || json.Unmarshal(line, &row) != nil || row.Part != r.part+1 ||
			len(row.Data) == 0 || len(row.Data) > configChunkSize || r.routing > 1 && len(row.Data) != configChunkSize ||
			len(r.data)+len(row.Data) > maxCustomRulesBytes {
			return bad()
		}
		r.data = append(r.data, row.Data...)
		r.part++
		r.routing--
		if r.routing == 0 {
			if json.Unmarshal(r.data, &full.CustomRules) != nil || len(full.CustomRules) == 0 || !validCustomRules(full.CustomRules) {
				return bad()
			}
			r.data = nil
			r.part = 0
		}
	case "requestTemplateName":
		var row requestTemplateNameLine
		if p == nil || r.rules != 0 || r.templates != 0 || r.names <= 0 || json.Unmarshal(line, &row) != nil || row.Name == nil {
			return bad()
		}
		key := TemplateKey{Type: row.Type, Name: *row.Name}
		if !key.validNameRecord() {
			return bad()
		}
		if _, found := p.TemplateNames[key]; found {
			return bad()
		}
		p.TemplateNames[key] = struct{}{}
		r.names--
	default:
		return bad()
	}
	return nil
}

func validCustomRules(rules []json.RawMessage) bool {
	for _, rule := range rules {
		value := bytes.TrimSpace(rule)
		if len(value) == 0 || value[0] != '{' && value[0] != '[' {
			return false
		}
	}
	return true
}
