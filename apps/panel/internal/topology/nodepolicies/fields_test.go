package nodepolicies

import (
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestPolicyWriteValidation(t *testing.T) {
	rule := func(match map[string]any, action map[string]any) any {
		return map[string]any{"match": match, "action": action}
	}
	for _, tc := range []struct {
		label string
		body  any
		bad   int
	}{
		{"name missing", map[string]any{}, 1}, {"null", nil, 1}, {"name required", map[string]any{"name": ""}, 1},
		{"utf8 codepoints", map[string]any{"name": strings.Repeat("😀", 64), "description": nil}, 0},
		{"too long", map[string]any{"name": strings.Repeat("😀", 65)}, 1}, {"rules nonarray", map[string]any{"name": "x", "rules": nil}, 1},
		{"wrong matcher kinds", map[string]any{"name": "x", "rules": []any{rule(map[string]any{"domain": []any{"geoip:ru"}, "ip": []any{"full:localhost"}, "port": "100–200", "protocol": []any{"smtp"}}, map[string]any{"kind": "cascade"})}}, 5},
		{"malformed rule UUID", map[string]any{"name": "x", "rules": []any{map[string]any{"id": "foo", "action": map[string]any{"kind": "direct"}}}}, 1},
		{"direction on block", map[string]any{"name": "x", "rules": []any{rule(map[string]any{}, map[string]any{"kind": "block", "directionId": uuid.NewString()})}}, 1},
		{"correct rules", map[string]any{"name": "x", "rules": []any{rule(map[string]any{"domain": []any{"geosite:ru", "regexp:(?=host)host"}, "ip": []any{"geoip:ru", "192.0.2.1/24"}, "port": "443, 512-1000", "protocol": []any{"tls", "udp"}, "network": "tcp,udp"}, map[string]any{"kind": "direct"})}}, 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := parsePolicy(tc.body, true)
			got := 0
			if err != nil {
				got = len(err.Fields["issues"].([]any))
			}
			if got != tc.bad {
				t.Fatalf("got %d issues, expected %d: %v", got, tc.bad, err)
			}
		})
	}
	for _, p := range []string{"1-65535", "00080", "53, 1000-1200"} {
		if !validPorts(p) {
			t.Fatal(p)
		}
	}
	for _, p := range []string{"", "0", "65536", "40-4", "80,", "80-", "80–81", "+80", " 1 - 2 "} {
		if validPorts(p) {
			t.Fatal(p)
		}
	}
	e, err := parsePolicy(map[string]any{"description": nil}, false)
	if err != nil || !e.describe || e.rules != nil {
		t.Fatal(e, err)
	}
	e, err = parsePolicy(map[string]any{"rules": []any{}}, false)
	if err != nil || e.rules == nil || e.describe {
		t.Fatal(e, err)
	}
}
