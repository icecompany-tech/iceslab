package preview

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const states = "active|expiring|expired|limited|disabled"
const languages = "ru|en"

const (
	keyTitle  = "subscriptionProfileTitle"
	keyLocale = "subscriptionPageLocale"
	keyApps   = "subscriptionPageApps"
	keyDead   = "subscriptionDeadTexts"
)

// The fields and spelling are shared with the existing Fastify Redis tickets.
// Draft values retain the distinction between absent, explicit null and empty.
type ticket struct {
	State string          `json:"state,omitempty"`
	Lang  string          `json:"lang,omitempty"`
	Draft *map[string]any `json:"draft,omitempty"`
}

type validation struct{ issues []any }

func (v *validation) issue(code, message string, path []any, fields map[string]any) {
	if fields == nil {
		fields = make(map[string]any)
	}
	if path == nil {
		path = []any{}
	}
	fields["code"], fields["message"], fields["path"] = code, message, path
	v.issues = append(v.issues, fields)
}

func invalidKind(value any) string {
	switch value.(type) {
	case httpjson.AbsentBody:
		return "undefined"
	case nil:
		return "null"
	case string:
		return "string"
	case map[string]any:
		return "object"
	case []any, []string:
		return "array"
	case bool:
		return "boolean"
	default:
		return "number"
	}
}

func (v *validation) invalidType(expected string, value any, path []any) {
	v.issue("invalid_type", "Invalid input: expected "+expected+", received "+invalidKind(value), path, map[string]any{"expected": expected})
}

func (v *validation) object(value any, path []any) (map[string]any, bool) {
	fields, ok := value.(map[string]any)
	if !ok {
		v.invalidType("object", value, path)
	}
	return fields, ok
}

func (v *validation) oneOf(value any, options string, path []any) string {
	if s, ok := value.(string); ok && optionMatches(s, options) {
		return s
	}
	allowed := strings.Split(options, "|")
	quoted := make([]string, len(allowed))
	for i, option := range allowed {
		quoted[i] = fmt.Sprintf("%q", option)
	}
	v.issue("invalid_value", "Invalid option: expected one of "+strings.Join(quoted, "|"), path, map[string]any{"values": allowed})
	return ""
}

func optionMatches(value, options string) bool {
	for len(options) > 0 {
		part := options
		if i := strings.IndexByte(options, '|'); i >= 0 {
			part, options = options[:i], options[i+1:]
		} else {
			options = ""
		}
		if value == part {
			return true
		}
	}
	return false
}

func (v *validation) boundedText(value any, low, high int, path []any) string {
	text, ok := value.(string)
	if !ok {
		v.invalidType("string", value, path)
		return ""
	}
	size := httpjson.UTF16Length(text)
	if size < low {
		v.issue("too_small", fmt.Sprintf("Too small: expected string to have >=%d characters", low), path,
			map[string]any{"origin": "string", "minimum": low, "inclusive": true})
	}
	if size > high {
		v.issue("too_big", fmt.Sprintf("Too big: expected string to have <=%d characters", high), path,
			map[string]any{"origin": "string", "maximum": high, "inclusive": true})
	}
	return text
}

func (v *validation) apps(value any) []string {
	allowed := snapshot.PageAppIDs()
	values, ok := value.([]any)
	if !ok {
		v.invalidType("array", value, []any{"draft", keyApps})
		return nil
	}
	if len(values) > len(allowed) {
		v.issue("too_big", fmt.Sprintf("Too big: expected array to have <=%d items", len(allowed)), []any{"draft", keyApps},
			map[string]any{"origin": "array", "maximum": len(allowed), "inclusive": true})
		return nil
	}
	out := make([]string, 0, len(values))
	for i, value := range values {
		id, ok := value.(string)
		if !ok || !slices.Contains(allowed, id) {
			v.issue("custom", "Invalid input", []any{"draft", keyApps, i}, nil)
		} else if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func (v *validation) deadTexts(value any) *subpage.DeadTexts {
	fields, ok := v.object(value, []any{"draft", keyDead})
	if !ok {
		return nil
	}
	texts := &subpage.DeadTexts{}
	for _, entry := range []struct {
		state string
		out   **subpage.LocalizedText
	}{{"expired", &texts.Expired}, {"limited", &texts.Limited}, {"disabled", &texts.Disabled}} {
		value, exists := fields[entry.state]
		if !exists {
			continue
		}
		words, ok := v.object(value, []any{"draft", keyDead, entry.state})
		if !ok {
			continue
		}
		text := &subpage.LocalizedText{}
		if ru, exists := words["ru"]; exists {
			text.RU = v.boundedText(ru, 0, 400, []any{"draft", keyDead, entry.state, "ru"})
		}
		if en, exists := words["en"]; exists {
			text.EN = v.boundedText(en, 0, 400, []any{"draft", keyDead, entry.state, "en"})
		}
		*entry.out = text
	}
	return texts
}

func (v *validation) draft(value any) *map[string]any {
	input, ok := v.object(value, []any{"draft"})
	if !ok {
		return nil
	}
	fields := make(map[string]any, len(input))
	known := []string{keyTitle, keyLocale, keyApps, keyDead}
	for _, key := range known {
		value, exists := input[key]
		if !exists {
			continue
		}
		if value == nil {
			fields[key] = nil
			continue
		}
		switch key {
		case keyTitle:
			fields[key] = v.boundedText(value, 1, 128, []any{"draft", key})
		case keyLocale:
			fields[key] = v.oneOf(value, languages, []any{"draft", key})
		case keyApps:
			fields[key] = v.apps(value)
		case keyDead:
			fields[key] = v.deadTexts(value)
		}
	}
	var unknown []string
	for key := range input {
		if !slices.Contains(known, key) {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		quoted := make([]string, len(unknown))
		for i, key := range unknown {
			quoted[i] = fmt.Sprintf("%q", key)
		}
		noun := "key"
		if len(quoted) > 1 {
			noun = "keys"
		}
		v.issue("unrecognized_keys", "Unrecognized "+noun+": "+strings.Join(quoted, ", "), []any{"draft"}, map[string]any{"keys": unknown})
	}
	return &fields
}

func (v *validation) refusal() *httpjson.Answer {
	if len(v.issues) == 0 {
		return nil
	}
	return &httpjson.Answer{Status: 400, Body: map[string]any{
		"error": httpjson.CodeInvalidInput, "message": "Invalid input", "issues": v.issues,
	}}
}

func parseTicket(value any) (ticket, *httpjson.Answer) {
	var v validation
	var out ticket
	fields, ok := v.object(value, nil)
	if ok {
		if state, exists := fields["state"]; exists {
			out.State = v.oneOf(state, states, []any{"state"})
		}
		if lang, exists := fields["lang"]; exists {
			out.Lang = v.oneOf(lang, languages, []any{"lang"})
		}
		if draft, exists := fields["draft"]; exists {
			out.Draft = v.draft(draft)
		}
	}
	return out, v.refusal()
}

func parseStoredTicket(raw string) (ticket, error) {
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return ticket{}, errInternal()
	}
	out, refusal := parseTicket(value)
	if refusal != nil {
		return ticket{}, refusal
	}
	return out, nil
}

func queryValue(raw url.Values, key string, fields map[string]any) {
	if values := raw[key]; len(values) == 1 {
		fields[key] = values[0]
	} else if len(values) > 1 {
		fields[key] = values
	}
}
