// Package routingpresets holds the device routing presets: three built in and the
// operator's own, which the client formats render into a device's rules.
package routingpresets

import (
	"context"
	"encoding/json"
	"fmt"
)

// Rule is one rule of a preset, first match wins. A device can only go direct,
// block or tunnel.
type Rule struct {
	// ID is <preset>:<index>: rules carry none of their own, the screen keys its
	// rows by it.
	ID     string   `json:"id"`
	Match  []string `json:"match"`
	Action string   `json:"action"`
	Note   string   `json:"note"`
}

// Preset is one preset as the admin API gives it.
type Preset struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	BuiltIn bool   `json:"builtIn"`
	Rules   []Rule `json:"rules"`
}

// Row is a stored preset, its rules as they lie in the column.
type Row struct {
	ID    string
	Name  string
	Rules []byte
}

type reader interface {
	List(ctx context.Context) ([]Row, error)
}

// Service answers the module's questions.
type Service struct{ store reader }

// New builds the service over its store.
func New(store reader) *Service { return &Service{store: store} }

// List gives the built-ins first, then the operator's by name.
func (s *Service) List(ctx context.Context) ([]Preset, error) {
	rows, err := s.store.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("routing presets: %w", err)
	}
	out := builtIns()
	for _, r := range rows {
		out = append(out, Preset{ID: r.ID, Name: r.Name, BuiltIn: false, Rules: withIDs(r.ID, parseRules(r.Rules))})
	}
	return out, nil
}

// parseRules reads the column. Anything that is not a list is no rules, as the old
// reader takes it (routing-presets.service.ts:85).
func parseRules(blob []byte) []Rule {
	var rules []Rule
	if err := json.Unmarshal(blob, &rules); err != nil {
		return nil
	}
	return rules
}

func withIDs(presetID string, rules []Rule) []Rule {
	out := make([]Rule, 0, len(rules))
	for i, r := range rules {
		r.ID = fmt.Sprintf("%s:%d", presetID, i)
		if r.Match == nil {
			r.Match = []string{}
		}
		out = append(out, r)
	}
	return out
}

// builtIns are the three read-only presets, in their fixed order.
func builtIns() []Preset {
	builtIn := func(id string, rules ...Rule) Preset {
		return Preset{ID: id, Name: id, BuiltIn: true, Rules: withIDs(id, rules)}
	}
	block := func(match ...string) Rule { return Rule{Match: match, Action: "block"} }
	direct := func(match ...string) Rule { return Rule{Match: match, Action: "direct"} }
	return []Preset{
		builtIn("proxy-all"),
		builtIn("ru-split",
			block("geosite:category-ads-all"),
			direct("geosite:category-ru", "geosite:category-gov-ru"),
			direct("geoip:private", "geoip:ru"),
		),
		builtIn("cn-split",
			block("geosite:category-ads-all"),
			direct("geosite:cn"),
			direct("geoip:private", "geoip:cn"),
		),
	}
}
