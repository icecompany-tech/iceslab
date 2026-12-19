package httpjson

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
)

// Query keeps repeated and explicitly empty values for scalar Zod fields.
// Huma's string binder represents both an absent parameter and ?field= as "".
type Query struct{ values url.Values }

// ParseQuery follows Fastify's fast-querystring: & separates fields, a literal
// semicolon is data, and a failed percent decode leaves the field intact.
func ParseQuery(raw string) url.Values {
	values := make(url.Values)
	for pair := range strings.SplitSeq(raw, "&") {
		if pair == "" {
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		values.Add(decodeQueryPart(key), decodeQueryPart(value))
	}
	return values
}

func (q *Query) Resolve(ctx huma.Context) []error {
	q.values = ParseQuery(ctx.URL().RawQuery)
	return nil
}

func decodeQueryPart(s string) string {
	value, err := url.QueryUnescape(s)
	if err != nil || !utf8.ValidString(value) {
		return strings.ReplaceAll(s, "+", " ")
	}
	return value
}

// StringParam documents the scalar handled by Query.
func StringParam(name string, required bool) *huma.Param {
	return &huma.Param{Name: name, In: "query", Required: required, Schema: &huma.Schema{Type: "string"}}
}

// UUID reads z.uuid() in a Zod object, collecting issues in schema field order.
func (q *Query) UUID(check *Check, field string, required bool) *uuid.UUID {
	values := q.values[field]
	if len(values) == 0 && !required {
		return nil
	}
	if len(values) != 1 {
		received := "array"
		if len(values) == 0 {
			received = "undefined"
		}
		check.Issue(map[string]any{
			"expected": "string", "code": "invalid_type", "path": []string{field},
			"message": "Invalid input: expected string, received " + received,
		})
		return nil
	}
	id, refusal := ParseUUID(field, values[0])
	if refusal != nil {
		check.issues = append(check.issues, refusal.Fields["issues"].([]any)...)
		return nil
	}
	return &id
}
