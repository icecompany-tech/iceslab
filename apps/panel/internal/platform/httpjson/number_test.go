package httpjson_test

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestMillionOffsetMessage(t *testing.T) {
	var c httpjson.Check
	c.Number("offset", "1000001", httpjson.NumberRules{Max: new(1000000.0)})
	if m := c.Refusal().Fields["issues"].([]any)[0].(map[string]any)["message"]; m != "Too big: expected number to be <=1000000" {
		t.Fatal(m)
	}
}
func TestZodNumberBoundaries(t *testing.T) {
	for _, tc := range []struct{ value, code, message string }{
		{"-1.25", "invalid_type", "Invalid input: expected int, received number"},
		{"Infinity", "invalid_type", "Invalid input: expected number, received Infinity"},
		{"-1e500", "invalid_type", "Invalid input: expected number, received -Infinity"},
		{"0x10000000000000000", "too_big", "Too big: expected int to be <=9007199254740991"},
	} {
		var check httpjson.Check
		check.Number("page", tc.value, httpjson.NumberRules{Int: true, Positive: true})
		refusal := check.Refusal()
		if refusal == nil {
			t.Fatalf("%s accepted", tc.value)
		}
		issues := refusal.Fields["issues"].([]any)
		if len(issues) != 1 {
			t.Fatalf("%s returned %d issues", tc.value, len(issues))
		}
		issue := issues[0].(map[string]any)
		if issue["code"] != tc.code || issue["message"] != tc.message {
			t.Errorf("%s: %v", tc.value, issue)
		}
	}
	var check httpjson.Check
	if n, ok := check.Number("limit", "\uFEFF0xA\u00A0", httpjson.NumberRules{Int: true}); !ok || n != 10 {
		t.Fatal("expected ECMAScript whitespace around a radix literal")
	}
}
