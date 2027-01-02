package httpjson

import (
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// OptionalEnum reads z.enum(values).optional(). Only an absent field is omitted.
func (q *Query) OptionalEnum(field string, values []string) (*string, *kernel.Refusal) {
	input := q.values[field]
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) == 1 && slices.Contains(values, input[0]) {
		return &input[0], nil
	}
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, `"`+v+`"`)
	}
	return nil, invalid(map[string]any{
		"code":    "invalid_value",
		"values":  values,
		"path":    []string{field},
		"message": "Invalid option: expected one of " + strings.Join(quoted, "|"),
	})
}
