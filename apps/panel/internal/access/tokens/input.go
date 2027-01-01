package tokens

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

type tokenFields struct {
	httpjson.Check
	object      map[string]any
	invalidType bool
}

func knownScope(value string) bool {
	if value == "*" || value == "monitor:read" || value == "sub:read" {
		return true
	}
	resource, verb, ok := strings.Cut(value, ":")
	if !ok || (verb != "read" && verb != "write") {
		return false
	}
	switch resource {
	case "users", "nodes", "profiles", "bindings", "hosts", "squads", "srr", "regions", "cascades", "hwid-devices", "settings", "recipes", "dashboard", "queues", "system", "route-policies", "node-policies", "named-outbounds", "geo-sets", "rule-sets", "routing-presets", "subscription-templates":
		return true
	}
	return false
}

func (f *tokenFields) wrong(expected string, path []any, v any) {
	f.invalidType = true
	f.Issue(httpjson.BodyTypeIssue(expected, path, v))
}
func (f *tokenFields) custom(path []any, msg string) {
	f.Issue(map[string]any{"code": "custom", "path": path, "message": msg})
}

func (f *tokenFields) length(origin string, path []any, n, minSize, maxSize int) {
	issue := map[string]any{"origin": origin, "inclusive": true, "path": path}
	unit := "characters"
	if origin == "array" {
		unit = "items"
	}
	switch {
	case n < minSize:
		issue["code"] = "too_small"
		issue["minimum"] = minSize
		issue["message"] = fmt.Sprintf("Too small: expected %s to have >=%d %s", origin, minSize, unit)
	case n > maxSize:
		issue["code"] = "too_big"
		issue["maximum"] = maxSize
		issue["message"] = fmt.Sprintf("Too big: expected %s to have <=%d %s", origin, maxSize, unit)
	default:
		return
	}
	f.Issue(issue)
}

func (f *tokenFields) stringList(field string) []string {
	raw, present := f.object[field]
	if !present || (field == "operations" && raw == nil) {
		return nil
	}
	path := []any{field}
	array, ok := raw.([]any)
	if !ok {
		f.wrong("array", path, raw)
		return nil
	}
	maxLength, maxItems, minItems := 64, 32, 1
	if field == "operations" {
		maxLength, minItems = 128, 0
		ids, _ := auth.SelectableOperations()
		maxItems = len(ids)
	}
	values := make([]string, 0, len(array))
	typed, known, unique := true, true, true
	seen := map[string]bool{}
	for i, v := range array {
		s, ok := v.(string)
		if !ok {
			f.wrong("string", []any{field, i}, v)
			typed = false
			continue
		}
		f.length("string", []any{field, i}, httpjson.UTF16Length(s), 0, maxLength)
		values = append(values, s)
		if field == "scopes" {
			known = known && knownScope(s)
		} else {
			known = known && auth.OperationScope(s) != ""
			if seen[s] {
				unique = false
			}
			seen[s] = true
		}
	}
	f.length("array", path, len(array), minItems, maxItems)
	if typed && !known {
		if field == "operations" {
			f.custom(path, "Unknown operation")
		} else {
			f.custom(path, "Unknown scope")
		}
	}
	if typed && !unique {
		f.custom(path, "Duplicate operation")
	}
	return values
}

func readEdit(ctx context.Context, create bool) (edit, *httpjson.Answer) {
	v, parsed := httpjson.ParsedBody(ctx)
	if !parsed {
		return edit{}, internalError()
	}
	obj, ok := v.(map[string]any)
	f := tokenFields{object: obj}
	if !ok {
		f.wrong("object", []any{}, v)
		return edit{}, httpjson.Refused(400, f.Refusal())
	}
	var data edit
	raw, hasName := obj["name"]
	if hasName || create {
		if !hasName {
			raw = httpjson.AbsentBody{}
		}
		if name, ok := raw.(string); ok {
			name = names.Trim(name)
			f.length("string", []any{"name"}, httpjson.UTF16Length(name), 1, 64)
			data.name = &name
		} else {
			f.wrong("string", []any{"name"}, raw)
		}
	}
	data.scopes = f.stringList("scopes")
	data.operations = f.stringList("operations")
	_, data.setOperations = obj["operations"]
	if create {
		if _, set := obj["scopes"]; !set {
			if data.setOperations && !f.invalidType {
				f.custom([]any{}, "Choose scopes for an operation selection")
			} else {
				f.wrong("array", []any{"scopes"}, httpjson.AbsentBody{})
			}
		}
	} else {
		rev, exists := obj["expectedRevision"]
		if !exists {
			rev = httpjson.AbsentBody{}
		}
		if n, ok := rev.(json.Number); ok {
			v, valid := f.Number("expectedRevision", n.String(), httpjson.NumberRules{Int: true, Positive: true})
			if valid {
				data.revision = int64(v)
			} else if asFloat, _ := n.Float64(); asFloat != float64(int64(asFloat)) {
				f.invalidType = true
			}
		} else {
			f.wrong("number", []any{"expectedRevision"}, rev)
		}
		var extra []string
		for _, key := range httpjson.ParsedObjectKeys(ctx) {
			if !slices.Contains([]string{"name", "scopes", "operations", "expectedRevision"}, key) {
				extra = append(extra, key)
			}
		}
		if len(extra) > 0 {
			label := "Unrecognized key: "
			if len(extra) > 1 {
				label = "Unrecognized keys: "
			}
			quoted := make([]string, len(extra))
			for i, k := range extra {
				quoted[i] = fmt.Sprintf("%q", k)
			}
			f.Issue(map[string]any{"code": "unrecognized_keys", "keys": extra, "path": []any{}, "message": label + strings.Join(quoted, ", ")})
		}
		if !f.invalidType && !hasName && data.scopes == nil && !data.setOperations {
			f.custom([]any{}, "No changes")
		}
	}
	if refusal := f.Refusal(); refusal != nil {
		return edit{}, httpjson.Refused(400, refusal)
	}
	return data, nil
}
