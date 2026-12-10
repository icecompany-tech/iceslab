package profileinput

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	whatwg "github.com/nlnwa/whatwg-url/url"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Issue map[string]any
type ValidationError struct{ Issues []Issue }

func (*ValidationError) Error() string { return "Invalid input" }

type ctx struct{ issues []Issue }
type rule func(*ctx, []any, any) any
type constraint func(*ctx, []any, any)
type field struct {
	name string
	r    rule
}
type absent struct{}

func sub(p []any, s any) []any { return append(p[:len(p):len(p)], s) }
func (c *ctx) add(p []any, code, msg string, meta Issue) {
	if meta == nil {
		meta = Issue{}
	}
	meta["code"] = code
	meta["message"] = msg
	meta["path"] = p
	c.issues = append(c.issues, meta)
}
func kind(v any) string {
	switch v.(type) {
	case absent:
		return "undefined"
	case string:
		return "string"
	case float64:
		if f := v.(float64); math.IsInf(f, 1) {
			return "Infinity"
		} else if math.IsInf(f, -1) {
			return "-Infinity"
		}
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "null"
}
func (c *ctx) wrong(p []any, w string, v any) {
	m := Issue{"expected": w}
	if w == "int" {
		m["format"] = "safeint"
	}
	c.add(p, "invalid_type", "Invalid input: expected "+w+", received "+kind(v), m)
}
func primitive(t string) rule {
	return func(c *ctx, p []any, v any) any {
		if kind(v) != t {
			c.wrong(p, t, v)
			return nil
		}
		return v
	}
}
func text() rule { return primitive("string") }
func numeric() rule {
	return func(c *ctx, p []any, v any) any {
		if f, ok := v.(float64); ok && math.IsInf(f, 0) {
			c.add(p, "invalid_type", "Invalid input: expected number, received "+kind(v), Issue{"expected": "number", "received": kind(v)})
			return nil
		}
		return primitive("number")(c, p, v)
	}
}
func boolean() rule { return primitive("boolean") }
func fields(fs ...field) rule {
	return func(c *ctx, p []any, v any) any {
		m, ok := v.(map[string]any)
		if !ok {
			c.wrong(p, "object", v)
			return nil
		}
		out := map[string]any{}
		for _, f := range fs {
			x, ok := m[f.name]
			if !ok {
				x = absent{}
			}
			y := f.r(c, sub(p, f.name), x)
			if _, skip := y.(absent); !skip {
				out[f.name] = y
			}
		}
		return out
	}
}
func array(r rule) rule {
	return func(c *ctx, p []any, v any) any {
		a, ok := v.([]any)
		if !ok {
			c.wrong(p, "array", v)
			return nil
		}
		out := make([]any, len(a))
		for i, x := range a {
			out[i] = r(c, sub(p, i), x)
		}
		return out
	}
}
func optional(r rule) rule {
	return func(c *ctx, p []any, v any) any {
		if _, ok := v.(absent); ok {
			return v
		}
		return r(c, p, v)
	}
}
func nullable(r rule) rule {
	return func(c *ctx, p []any, v any) any {
		if v == nil {
			return nil
		}
		return r(c, p, v)
	}
}
func withDefault(r rule, d any) rule {
	if n, ok := d.(int); ok {
		d = float64(n)
	}
	return func(c *ctx, p []any, v any) any {
		if _, ok := v.(absent); ok {
			return d
		}
		return r(c, p, v)
	}
}
func blocked(issues []Issue) bool {
	for _, i := range issues {
		switch i["code"] {
		case "invalid_type", "invalid_value", "invalid_union":
			return true
		}
	}
	return false
}
func checked(r rule, checks ...constraint) rule {
	return func(c *ctx, p []any, v any) any {
		// Zod bounds arrays before evaluating their children.
		if _, ok := v.([]any); ok {
			before := len(c.issues)
			for _, fn := range checks {
				fn(c, p, v)
			}
			if len(c.issues) > before {
				return nil
			}
			return r(c, p, v)
		}
		before := len(c.issues)
		out := r(c, p, v)
		if len(c.issues) > before {
			return out
		}
		for _, fn := range checks {
			fn(c, p, out)
			if blocked(c.issues[before:]) {
				break
			}
		}
		return out
	}
}
func integer() constraint {
	return func(c *ctx, p []any, v any) {
		n, ok := v.(float64)
		if !ok {
			return
		}
		if math.Trunc(n) != n {
			c.wrong(p, "int", v)
			return
		}
		const safe float64 = 9007199254740991
		if math.Abs(n) > safe {
			max := n > 0
			code, msg, k, lim := "too_small", "Too small: expected int to be >=-9007199254740991", "minimum", -safe
			if max {
				code, msg, k, lim = "too_big", "Too big: expected int to be <=9007199254740991", "maximum", safe
			}
			c.add(p, code, msg, Issue{"origin": "int", "inclusive": true, k: lim, "note": "Integers must be within the safe integer range."})
		}
	}
}
func limit(which string, n int, inc bool) constraint {
	return func(c *ctx, p []any, v any) {
		var val float64
		origin := kind(v)
		word, unit := "be", ""
		switch x := v.(type) {
		case string:
			val = float64(utf8.RuneCountInString(x))
			word, unit = "have", " characters"
		case []any:
			val = float64(len(x))
			word, unit = "have", " items"
		case float64:
			val = x
		default:
			return
		}
		small := which == "min_length" || which == "greater_than"
		code, label, key, op := "too_big", "big", "maximum", "<"
		if small {
			code, label, key, op = "too_small", "small", "minimum", ">"
		}
		if inc {
			op += "="
		}
		if (small && val < float64(n)) || (!small && val > float64(n)) || (!inc && val == float64(n)) {
			c.add(p, code, fmt.Sprintf("Too %s: expected %s to %s %s%d%s", label, origin, word, op, n, unit), Issue{"origin": origin, key: n, "inclusive": inc})
		}
	}
}
func format(f, pattern, msg string) constraint {
	var re *regexp.Regexp
	if pattern != "" {
		re = regexp.MustCompile(strings.ReplaceAll(pattern, `\/`, "/"))
	}
	return func(c *ctx, p []any, v any) {
		s, ok := v.(string)
		if !ok {
			return
		}
		m := Issue{"origin": "string", "format": f}
		message := msg
		switch f {
		case "url":
			_, e := whatwg.Parse(s)
			if e == nil {
				return
			}
			delete(m, "origin")
			message = "Invalid URL"
		default:
			if re.MatchString(s) {
				return
			}
			m["pattern"] = "/" + pattern + "/"
			if message == "" {
				if f == "email" {
					message = "Invalid email address"
				} else {
					message = "Invalid string: must match pattern /" + pattern + "/"
				}
			}
		}
		c.add(p, "invalid_format", message, m)
	}
}
func enum(vals ...string) rule {
	return func(c *ctx, p []any, v any) any {
		qs := make([]string, len(vals))
		for i, s := range vals {
			if s == v {
				return s
			}
			qs[i] = fmt.Sprintf("%q", s)
		}
		c.add(p, "invalid_value", "Invalid option: expected one of "+strings.Join(qs, "|"), Issue{"values": vals})
		return nil
	}
}
func literal(s string) rule {
	return func(c *ctx, p []any, v any) any {
		if s == v {
			return s
		}
		c.add(p, "invalid_value", fmt.Sprintf("Invalid input: expected %q", s), Issue{"values": []string{s}})
		return nil
	}
}
func either(rs ...rule) rule {
	return func(c *ctx, p []any, v any) any {
		errs := make([][]Issue, 0, len(rs))
		var only []Issue
		continuing := 0
		for _, r := range rs {
			local := new(ctx)
			out := r(local, []any{}, v)
			if len(local.issues) == 0 {
				return out
			}
			errs = append(errs, local.issues)
			if !blocked(local.issues) {
				continuing++
				only = local.issues
			}
		}
		if continuing == 1 {
			for _, i := range only {
				i["path"] = append(append([]any{}, p...), i["path"].([]any)...)
				c.issues = append(c.issues, i)
			}
			return nil
		}
		c.add(p, "invalid_union", "Invalid input", Issue{"errors": errs})
		return nil
	}
}
func nullableFlow() rule {
	return func(c *ctx, p []any, v any) any {
		if v == nil {
			return ""
		}
		if _, ok := v.(string); !ok {
			a, b := new(ctx), new(ctx)
			a.wrong([]any{}, "string", v)
			b.wrong([]any{}, "null", v)
			c.add(p, "invalid_union", "Invalid input", Issue{"errors": [][]Issue{a.issues, b.issues}})
			return nil
		}
		return checked(text(), limit("max_length", 64, true))(c, p, v)
	}
}
func networkRule() rule {
	return func(c *ctx, p []any, v any) any {
		if v == "tcp" {
			v = "raw"
		}
		return enum("raw", "xhttp", "ws", "grpc", "httpupgrade", "kcp")(c, p, v)
	}
}
func decode(body []byte) (any, error) {
	var raw any
	if !json.Valid(body) {
		return nil, errors.New("invalid profile JSON")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode create profile: %w", err)
	}
	return jsNumbers(raw), nil
}

// JavaScript parses overflowing exponents before the schema drops unknown fields.
func jsNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		f, _ := x.Float64()
		return f
	case map[string]any:
		for k, a := range x {
			x[k] = jsNumbers(a)
		}
	case []any:
		for i, a := range x {
			x[i] = jsNumbers(a)
		}
	}
	return v
}
func urlText() rule {
	return func(c *ctx, p []any, v any) any {
		if s, ok := v.(string); ok {
			return strings.TrimFunc(s, func(r rune) bool { return r == 0xfeff || (r != 0x85 && unicode.IsSpace(r)) })
		}
		return text()(c, p, v)
	}
}
