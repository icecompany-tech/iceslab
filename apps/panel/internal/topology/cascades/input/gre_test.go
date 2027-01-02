package input

import (
	"encoding/json"
	"testing"
)

func TestGRELinkParams(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		mtu       int
		valid     bool
	}{
		{"default", "{\"underlay\":\"gre\"}", 0, true},
		{"min", "{\"underlay\":\"gre\",\"greMtu\":1280}", 1280, true},
		{"max", "{\"underlay\":\"gre\",\"greMtu\":1476}", 1476, true},
		{"small", "{\"underlay\":\"gre\",\"greMtu\":1279}", 0, false},
		{"large", "{\"underlay\":\"gre\",\"greMtu\":1477}", 0, false},
		{"string", "{\"underlay\":\"gre\",\"greMtu\":\"1400\"}", 0, false},
		{"null", "{\"underlay\":\"gre\",\"greMtu\":null}", 0, false},
		{"fraction", "{\"underlay\":\"gre\",\"greMtu\":1400.5}", 0, false},
		{"awg", "{\"underlay\":\"awg\",\"greMtu\":1400}", 0, false},
		{"absent", "{\"greMtu\":1400}", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var issues []Issue
			value := params(&issues, json.RawMessage(tc.raw), []any{"linkParams"})
			if (len(issues) == 0) != tc.valid {
				t.Fatalf("validation issues: %v", issues)
			}
			if tc.valid && (value.Underlay == nil || *value.Underlay != "gre" ||
				(tc.mtu == 0 && value.GREMTU != nil) || (tc.mtu != 0 && (value.GREMTU == nil || *value.GREMTU != tc.mtu))) {
				t.Fatalf("unexpected GRE options: %+v", value)
			}
		})
	}
}

func TestGREOptionsThroughOperatorParser(t *testing.T) {
	body := `{
		"name":"gre",
		"positions":[{
			"nodeIds":["11111111-1111-4111-8111-111111111111"],"position":0,
			"entryProtocol":"xray","linkProtocol":"vless",
			"linkParams":{"underlay":"gre","greMtu":1420}
		}],
		"directions":[{"nodeIds":["22222222-2222-4222-8222-222222222222"]}]
	}`
	created, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	update, err := ParseUpdate([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, positions := range [][]Position{created.Positions, update.Positions} {
		if len(positions) != 1 || positions[0].LinkParams == nil || positions[0].LinkParams.GREMTU == nil || *positions[0].LinkParams.GREMTU != 1420 {
			t.Fatal("GRE MTU was lost")
		}
	}
}
