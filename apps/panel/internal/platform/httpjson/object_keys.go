package httpjson

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
)

// ParsedJSON returns the original object bytes for schema validation, preserving
// property order. Non-object values use their parsed JSON representation.
// An unframed empty request is represented by an empty slice.
func ParsedJSON(ctx context.Context) ([]byte, bool) {
	p, ok := ctx.Value(parsedBodyKey{}).(parsedBody)
	if !ok {
		return nil, false
	}
	if p.object != nil {
		return bytes.Clone(p.object), true
	}
	if _, absent := p.value.(AbsentBody); absent {
		return nil, true
	}
	b, err := json.Marshal(p.value)
	return b, err == nil
}

// ParsedObjectKeys returns Object.keys order for schema errors involving extra fields.
// Order is needed only when a strict object has rejected more than one field.
func ParsedObjectKeys(ctx context.Context) []string {
	p, _ := ctx.Value(parsedBodyKey{}).(parsedBody)
	if len(p.object) == 0 {
		return nil
	}
	return ObjectKeys(p.object)
}

// ParsedFieldKeys reads the property order of a nested request object for exact schema errors.
func ParsedFieldKeys(ctx context.Context, field string) []string {
	p, ok := ctx.Value(parsedBodyKey{}).(parsedBody)
	if !ok || p.object == nil {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(p.object, &obj); err != nil {
		return nil
	}
	return ObjectKeys(obj[field])
}

// ObjectKeys enumerates unique keys of a JSON object. ECMAScript puts array index
// keys first, then other keys in insertion order, including duplicate assignments.
func ObjectKeys(raw []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil
	}
	seen := map[string]bool{}
	names := []string{}
	indices := []uint64{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := t.(string)
		if !ok {
			return nil
		}
		var v json.RawMessage
		if err = dec.Decode(&v); err != nil {
			return nil
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		n, err := strconv.ParseUint(key, 10, 32)
		if err == nil && n < 1<<32-1 && strconv.FormatUint(n, 10) == key {
			indices = append(indices, n)
		} else {
			names = append(names, key)
		}
	}
	slices.Sort(indices)
	ordered := make([]string, 0, len(seen))
	for _, n := range indices {
		ordered = append(ordered, strconv.FormatUint(n, 10))
	}
	return append(ordered, names...)
}
