package snapshot

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/pgconv"
)

type RequestPolicy struct {
	ExtendedFrames bool // Bodies and format-specific settings for the four additional template types are complete.
	DefaultFormat  string
	Rules          []RequestRule                         // enabled only, in first-match order
	TemplateNames  map[TemplateKey]struct{}              // other framed formats: nil means the producer did not inventory them
	Templates      map[string]map[string]RequestTemplate // type → exact name
}

// TemplateKey preserves a stored name verbatim in the scope of its template type.
type TemplateKey struct{ Type, Name string }

func (k TemplateKey) validNameRecord() bool {
	switch k.Type {
	case "stash", "clash", "xray-json", "xray-json-array":
		return utf8.ValidString(k.Name) && utf8.RuneCountInString(k.Name) <= 64
	default:
		return false
	}
}

type RequestRule struct {
	ID           string  `json:"id"`
	Priority     int     `json:"priority"`
	Pattern      string  `json:"pattern,omitempty"`
	Format       string  `json:"format"`
	TemplateName *string `json:"templateName,omitempty"`
	Unavailable  bool    `json:"unavailable,omitempty"`
}

type RequestTemplate struct {
	ID, Type, Name, Body string
	Unavailable          bool
}

func (p *RequestPolicy) Clone() *RequestPolicy {
	if p == nil {
		return nil
	}
	copy := *p
	copy.TemplateNames = maps.Clone(p.TemplateNames)
	copy.Rules = slices.Clone(p.Rules)
	for i, r := range copy.Rules {
		if r.TemplateName != nil {
			name := *r.TemplateName
			copy.Rules[i].TemplateName = &name
		}
	}
	copy.Templates = maps.Clone(p.Templates)
	for typ, templates := range copy.Templates {
		copy.Templates[typ] = maps.Clone(templates)
	}
	return &copy
}

const maxTemplateUnits = 256 << 10
const maxTemplateBytes = 3 * maxTemplateUnits

func templateFits(body string) bool {
	if len(body) > maxTemplateBytes {
		return false
	}
	units := 0
	for _, r := range body {
		units += utf16.RuneLen(r)
		if units > maxTemplateUnits {
			return false
		}
	}
	return true
}

func validServerDescription(s string) bool {
	// Empty also represents SQL NULL. A JS trim removes BOM but not U+0085.
	if s == "" {
		return true
	}
	if utf8.RuneCountInString(s) > 200 || strings.TrimFunc(s, func(r rune) bool { return r == '\ufeff' || (r != '\u0085' && unicode.IsSpace(r)) }) == "" {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

func readRequestPolicy(ctx context.Context, q *sqlcgen.Queries, defaultFormat string) (*RequestPolicy, error) {
	rules, err := q.SubscriptionRequestRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("subscription response rules: %w", err)
	}
	rows, err := q.SubscriptionRequestTemplates(ctx)
	if err != nil {
		return nil, fmt.Errorf("subscription frames: %w", err)
	}
	p := &RequestPolicy{ExtendedFrames: true, TemplateNames: make(map[TemplateKey]struct{}), DefaultFormat: defaultFormat, Rules: make([]RequestRule, 0, len(rules)), Templates: make(map[string]map[string]RequestTemplate)}
	for _, r := range rules {
		p.Rules = append(p.Rules, RequestRule{ID: pgconv.UUID(r.ID), Priority: int(r.Priority), Pattern: r.Pattern,
			Format: r.Format, TemplateName: pgconv.Text(r.TemplateName), Unavailable: r.Unavailable})
	}
	for _, r := range rows {
		t := RequestTemplate{ID: pgconv.UUID(r.ID), Type: r.Type, Name: r.Name, Unavailable: r.Unavailable || !templateFits(r.Body)}
		if key := (TemplateKey{Type: t.Type, Name: t.Name}); key.validNameRecord() {
			p.TemplateNames[key] = struct{}{}
		}
		if !t.Unavailable {
			t.Body = r.Body
		}
		if p.Templates[t.Type] == nil {
			p.Templates[t.Type] = map[string]RequestTemplate{}
		}
		p.Templates[t.Type][t.Name] = t
	}
	return p, nil
}
