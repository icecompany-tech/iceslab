package httpjson

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// Check collects zod's issues for one schema in the order of its fields, word for
// word, and refuses with all of them at once as zod does. The methods are the
// checks the old routes' schemas use; each takes the raw value as the request
// carried it.
type Check struct{ issues []any }

// Issue adds one issue as it is.
func (c *Check) Issue(issue map[string]any) { c.issues = append(c.issues, issue) }

// Refusal is nil when nothing was found, else the old backend's 400.
func (c *Check) Refusal() *kernel.Refusal {
	if len(c.issues) == 0 {
		return nil
	}
	return &kernel.Refusal{Code: CodeInvalidInput, Message: "Invalid input", Fields: map[string]any{"issues": c.issues}}
}

// UTF16Length counts the code units JavaScript uses for String.length.
func UTF16Length(s string) int {
	var n int
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// Length counts Unicode code points as Zod's string bounds do. A zero bound is unused.
func (c *Check) Length(field, value string, minLen, maxLen int) bool {
	n := utf8.RuneCountInString(value)
	if minLen > 0 && n < minLen {
		c.Issue(map[string]any{
			"origin": "string", "code": "too_small", "minimum": minLen, "inclusive": true, "path": []string{field},
			"message": fmt.Sprintf("Too small: expected string to have >=%d characters", minLen),
		})
		return false
	}
	if maxLen > 0 && n > maxLen {
		c.Issue(map[string]any{
			"origin": "string", "code": "too_big", "maximum": maxLen, "inclusive": true, "path": []string{field},
			"message": fmt.Sprintf("Too big: expected string to have <=%d characters", maxLen),
		})
		return false
	}
	return true
}

// Enum is z.enum(values).
func (c *Check) Enum(field, value string, values []string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, `"`+v+`"`)
	}
	c.Issue(map[string]any{
		"code": "invalid_value", "values": values, "path": []string{field},
		"message": "Invalid option: expected one of " + strings.Join(quoted, "|"),
	})
	return false
}

// Regex is z.string().regex(re, message).
func (c *Check) Regex(field, value, source, message string) bool {
	if regexp.MustCompile(source).MatchString(value) {
		return true
	}
	c.Issue(map[string]any{
		"origin": "string", "code": "invalid_format", "format": "regex", "pattern": "/" + source + "/",
		"path": []string{field}, "message": message,
	})
	return false
}

// PermissiveUUID is the old backend's PermissiveUuid (uuid-schema.ts).
func (c *Check) PermissiveUUID(field, value string) bool {
	return c.Regex(field, value, permissiveUUIDSource, "Invalid UUID")
}

// isoDateSource is z.iso.date()'s pattern.
const isoDateSource = `^(?:(?:\d\d[2468][048]|\d\d[13579][26]|\d\d0[48]|[02468][048]00|[13579][26]00)-02-29|\d{4}-(?:(?:0[13578]|1[02])-(?:0[1-9]|[12]\d|3[01])|(?:0[469]|11)-(?:0[1-9]|[12]\d|30)|(?:02)-(?:0[1-9]|1\d|2[0-8])))$`

// ISODate is z.iso.date().
func (c *Check) ISODate(field, value string) bool {
	if regexp.MustCompile(isoDateSource).MatchString(value) {
		return true
	}
	c.Issue(map[string]any{
		"origin": "string", "code": "invalid_format", "format": "date", "pattern": "/" + isoDateSource + "/",
		"path": []string{field}, "message": "Invalid ISO date",
	})
	return false
}

// NumberRules are the checks after z.coerce.number().
type NumberRules struct {
	Int         bool
	Positive    bool
	NonNegative bool
	Min         *float64
	Max         *float64
}

// Number is z.coerce.number() with its checks: Number(value), then each check, all
// of them reported.
func (c *Check) Number(field, value string, r NumberRules) (float64, bool) {
	n := jsNumber(value)
	if math.IsNaN(n) || math.IsInf(n, 0) {
		received := "NaN"
		if math.IsInf(n, 1) {
			received = "Infinity"
		} else if math.IsInf(n, -1) {
			received = "-Infinity"
		}
		c.Issue(map[string]any{
			"expected": "number", "code": "invalid_type", "received": received, "path": []string{field},
			"message": "Invalid input: expected number, received " + received,
		})
		return 0, false
	}
	ok := true
	if r.Int && n != math.Trunc(n) {
		c.Issue(map[string]any{
			"expected": "int", "format": "safeint", "code": "invalid_type", "path": []string{field},
			"message": "Invalid input: expected int, received number",
		})
		return 0, false // safeint aborts subsequent checks on a fraction
	}
	const maxSafe = 1<<53 - 1
	if r.Int && math.Abs(n) > maxSafe {
		issue := map[string]any{
			"origin": "int", "inclusive": true, "path": []string{field},
			"note": "Integers must be within the safe integer range.",
		}
		if n > 0 {
			issue["code"], issue["maximum"], issue["message"] = "too_big", int64(maxSafe), "Too big: expected int to be <=9007199254740991"
		} else {
			issue["code"], issue["minimum"], issue["message"] = "too_small", int64(-maxSafe), "Too small: expected int to be >=-9007199254740991"
		}
		c.Issue(issue)
		ok = false
	}
	if r.Positive && n <= 0 {
		c.Issue(map[string]any{
			"origin": "number", "code": "too_small", "minimum": 0, "inclusive": false, "path": []string{field},
			"message": "Too small: expected number to be >0",
		})
		ok = false
	}
	if r.NonNegative && n < 0 {
		c.Issue(map[string]any{
			"origin": "number", "code": "too_small", "minimum": 0, "inclusive": true, "path": []string{field},
			"message": "Too small: expected number to be >=0",
		})
		ok = false
	}
	if r.Min != nil && n < *r.Min {
		c.Issue(map[string]any{
			"origin": "number", "code": "too_small", "minimum": *r.Min, "inclusive": true, "path": []string{field},
			"message": "Too small: expected number to be >=" + strconv.FormatFloat(*r.Min, 'f', -1, 64),
		})
		ok = false
	}
	if r.Max != nil && n > *r.Max {
		c.Issue(map[string]any{
			"origin": "number", "code": "too_big", "maximum": *r.Max, "inclusive": true, "path": []string{field},
			"message": "Too big: expected number to be <=" + strconv.FormatFloat(*r.Max, 'f', -1, 64),
		})
		ok = false
	}
	return n, ok
}

// Date is z.coerce.date(): new Date(value). The forms read are ISO 8601 ones; a
// date-time without an offset is read as UTC, where JavaScript reads it in the
// process's zone, and the free forms Date.parse also takes are refused.
func (c *Check) Date(field, value string) (time.Time, bool) {
	if t, ok := jsDate(value); ok {
		return t, true
	}
	c.Issue(map[string]any{
		"expected": "date", "code": "invalid_type", "received": "Invalid Date", "path": []string{field},
		"message": "Invalid input: expected date, received Date",
	})
	return time.Time{}, false
}

func jsDate(s string) (time.Time, bool) {
	for _, layout := range []string{
		"2006", "2006-01", "2006-01-02", time.RFC3339Nano, "2006-01-02T15:04Z07:00",
		"2006-01-02T15:04:05.999999999", "2006-01-02T15:04",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// jsNumber is Number(s) on a string: blank is 0, hex, octal and binary literals
// are read, anything else that is not a decimal is NaN.
func jsNumber(s string) float64 {
	t := strings.TrimFunc(s, func(r rune) bool {
		return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\uFEFF\u2028\u2029", r)
	})
	switch t {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	for prefix, base := range map[string]int{"0x": 16, "0X": 16, "0o": 8, "0O": 8, "0b": 2, "0B": 2} {
		if rest, ok := strings.CutPrefix(t, prefix); ok {
			if rest == "" || rest[0] == '+' || rest[0] == '-' {
				return math.NaN()
			}
			v, ok := new(big.Int).SetString(rest, base)
			if !ok {
				return math.NaN()
			}
			n, _ := v.Float64()
			return n
		}
	}
	if !regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`).MatchString(t) {
		return math.NaN()
	}
	// Out of range is Infinity or 0 in JavaScript too; ParseFloat gives both with the error.
	v, _ := strconv.ParseFloat(t, 64)
	return v
}
