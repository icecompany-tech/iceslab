package httpjson

import "encoding/json"

// BodyTypeIssue describes Zod's type error for a decoded field or array element.
func BodyTypeIssue(expected string, path []any, v any) map[string]any {
	var received string
	switch v.(type) {
	case AbsentBody:
		received = "undefined"
	case nil:
		received = "null"
	case bool:
		received = "boolean"
	case json.Number:
		received = "number"
	case []any:
		received = "array"
	case string:
		received = "string"
	default:
		received = "object"
	}
	return map[string]any{"code": "invalid_type", "expected": expected, "path": path, "message": "Invalid input: expected " + expected + ", received " + received}
}
