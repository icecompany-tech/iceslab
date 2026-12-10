package httpjson

import (
	"regexp"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// What the old backend's zod takes: z.uuid() wants a version digit 1-8 and the
// variant bits, or the nil and the max id. Its own PermissiveUuid (uuid-schema.ts)
// takes any 8-4-4-4-12.
const (
	strictUUIDSource     = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`
	permissiveUUIDSource = `^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`
)

// CodeInvalidInput is the old backend's answer to a request that does not parse.
const CodeInvalidInput = "VALIDATION_ERROR"

// ParseUUID reads a path parameter as the old routes do, and refuses as they do,
// with zod's issue word for word. The refusal answers 400.
func ParseUUID(field, value string) (uuid.UUID, *kernel.Refusal) {
	if !regexp.MustCompile(strictUUIDSource).MatchString(value) {
		return uuid.UUID{}, invalid(map[string]any{
			"origin":  "string",
			"code":    "invalid_format",
			"format":  "uuid",
			"pattern": "/" + strictUUIDSource + "/",
			"path":    []string{field},
			"message": "Invalid UUID",
		})
	}
	return parsed(value)
}

// ParsePermissiveUUID is ParseUUID for the routes on PermissiveUuid.
func ParsePermissiveUUID(field, value string) (uuid.UUID, *kernel.Refusal) {
	if !regexp.MustCompile(permissiveUUIDSource).MatchString(value) {
		return uuid.UUID{}, invalid(map[string]any{
			"origin":  "string",
			"code":    "invalid_format",
			"format":  "regex",
			"pattern": "/" + permissiveUUIDSource + "/",
			"path":    []string{field},
			"message": "Invalid UUID",
		})
	}
	return parsed(value)
}

func parsed(value string) (uuid.UUID, *kernel.Refusal) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.UUID{}, invalid(map[string]any{"message": err.Error()})
	}
	return id, nil
}

func invalid(issue map[string]any) *kernel.Refusal {
	return &kernel.Refusal{Code: CodeInvalidInput, Message: "Invalid input", Fields: map[string]any{"issues": []any{issue}}}
}
