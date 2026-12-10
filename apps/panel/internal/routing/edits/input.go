package edits

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

// Input keeps nested validation paths in the same order as the declared fields.
type Input struct {
	httpjson.Check
	Object  map[string]any
	Aborted bool
}

func Read(ctx context.Context) (*Input, *httpjson.Answer) {
	value, ok := httpjson.ParsedBody(ctx)
	if !ok {
		return nil, Failure(nil)
	}
	c := &Input{}
	c.Object, ok = value.(map[string]any)
	if !ok {
		c.Type("object", []any{}, value)
		return nil, c.Failure()
	}
	return c, nil
}
func (c *Input) Type(kind string, path []any, value any) {
	c.Aborted = true
	c.Issue(httpjson.BodyTypeIssue(kind, path, value))
}
func (c *Input) Custom(path []any, message string) {
	c.Issue(map[string]any{"code": "custom", "path": path, "message": message})
}
func (c *Input) Failure() *httpjson.Answer {
	if r := c.Refusal(); r != nil {
		return httpjson.Refused(400, r)
	}
	return nil
}
func (c *Input) Text(v any, path []any, trim bool, minLen, maxLen int, short, long string) *string {
	s, ok := v.(string)
	if !ok {
		c.Type("string", path, v)
		return nil
	}
	if trim {
		s = names.Trim(s)
	}
	n := utf8.RuneCountInString(s)
	if n < minLen {
		if short == "" {
			short = fmt.Sprintf("Too small: expected string to have >=%d characters", minLen)
		}
		c.Issue(map[string]any{"origin": "string", "code": "too_small", "minimum": minLen, "inclusive": true, "path": path, "message": short})
	}
	if maxLen >= 0 && n > maxLen {
		if long == "" {
			long = fmt.Sprintf("Too big: expected string to have <=%d characters", maxLen)
		}
		c.Issue(map[string]any{"origin": "string", "code": "too_big", "maximum": maxLen, "inclusive": true, "path": path, "message": long})
	}
	return &s
}
func Value(obj map[string]any, k string) any {
	if v, ok := obj[k]; ok {
		return v
	}
	return httpjson.AbsentBody{}
}
func (c *Input) Array(value any, path []any) []any {
	items, ok := value.([]any)
	if !ok {
		c.Type("array", path, value)
		return nil
	}
	// Zod aggregates element issues before applying bounds. Call ArraySize after traversing.
	return items
}
func (c *Input) ArraySize(n int, path []any, minLen, maxLen int, small string) {
	if n < minLen {
		if small == "" {
			small = fmt.Sprintf("Too small: expected array to have >=%d items", minLen)
		}
		c.Issue(map[string]any{"origin": "array", "code": "too_small", "minimum": minLen, "inclusive": true, "path": path, "message": small})
	}
	if n > maxLen {
		c.Issue(map[string]any{"origin": "array", "code": "too_big", "maximum": maxLen, "inclusive": true, "path": path, "message": fmt.Sprintf("Too big: expected array to have <=%d items", maxLen)})
	}
}
func (c *Input) Strings(value any, path []any, trim bool, minLen, maxLen, itemLimit int, small string) []string {
	list := c.Array(value, path)
	if list == nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for i, v := range list {
		if s := c.Text(v, append(slices.Clone(path), i), trim, 1, itemLimit, "", ""); s != nil {
			out = append(out, *s)
		}
	}
	c.ArraySize(len(list), path, minLen, maxLen, small)
	return out
}
func Quoted(values []string) string {
	out := make([]string, len(values))
	for i, s := range values {
		raw, _ := httpjson.Marshal(s)
		out[i] = string(raw)
	}
	return strings.Join(out, ", ")
}
func Failure(err error) *httpjson.Answer {
	var refusal *kernel.Refusal
	if errors.As(err, &refusal) {
		status := 400
		switch refusal.Code {
		case "NOT_FOUND":
			status = 404
		case "ROUTING_PRESET_BUILT_IN":
			status = 403
		case "CONFLICT", "ROUTE_POLICY_IN_USE", "ROUTING_PRESET_IN_USE", "NAME_TAKEN", "NAMED_OUTBOUND_NAME_TAKEN", "NAMED_OUTBOUND_IN_USE", "NAMED_OUTBOUND_TYPE_NOT_FOR_DIRECTION":
			status = 409
		}
		return httpjson.Refused(status, refusal)
	}
	return httpjson.Refused(500, kernel.Refuse("INTERNAL_ERROR", "Internal server error"))
}
