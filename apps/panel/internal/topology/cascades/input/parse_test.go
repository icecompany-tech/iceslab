package input

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestParseLegacyHops(t *testing.T) {
	nodeA, nodeB := uuid.New(), uuid.New()
	body, _ := json.Marshal(map[string]any{
		"name": "edge-chain", "hops": []any{
			map[string]any{"nodeId": nodeA, "position": 0, "entryProtocol": "xray", "linkProtocol": "vless"},
			map[string]any{"nodeId": nodeB, "position": 1, "linkProtocol": "vless"},
		},
	})
	c, err := Parse(body)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if c.Name != "edge-chain" || len(c.Hops) != 2 || c.Mode != "chain" || !c.Enabled || !c.HideHopsFromSub {
		t.Fatalf("unexpected normalized cascade: %+v", c)
	}
}

func TestParseRequiresPositionsAndDirectionsTogether(t *testing.T) {
	node := uuid.New()
	body, _ := json.Marshal(map[string]any{
		"name": "bad", "positions": []any{map[string]any{"nodeIds": []string{node.String()}, "position": 0}},
	})
	_, err := Parse(body)
	if err == nil {
		t.Fatal("Parse() error = nil, want validation error")
	}
	ve, ok := err.(*ValidationError)
	if !ok || len(ve.Issues) == 0 {
		t.Fatalf("error = %#v, want ValidationError with issues", err)
	}
}

func TestParseRejectsUnknownNestedLinkParam(t *testing.T) {
	nodeA, nodeB := uuid.New(), uuid.New()
	body, _ := json.Marshal(map[string]any{
		"name": "edge-chain", "hops": []any{
			map[string]any{"nodeId": nodeA, "position": 0},
			map[string]any{"nodeId": nodeB, "position": 1},
		},
		"positions": []any{map[string]any{"nodeIds": []string{nodeA.String()}, "position": 0, "linkParams": map[string]any{"unknown": true}}},
	})
	_, err := Parse(body)
	if err == nil {
		t.Fatal("Parse() error = nil, want validation error")
	}
}

func TestParseRejectsTooManyHopsAndBadUUID(t *testing.T) {
	hops := make([]map[string]any, MaxHops+1)
	for i := range hops {
		hops[i] = map[string]any{"nodeId": "not-a-uuid", "position": i}
	}
	body, _ := json.Marshal(map[string]any{"name": "too-long", "hops": hops})
	_, err := Parse(body)
	if err == nil {
		t.Fatal("Parse() error = nil, want validation error")
	}
	ve, ok := err.(*ValidationError)
	if !ok || len(ve.Issues) < MaxHops+1 {
		t.Fatalf("issues = %d, want UUID issues for every hop", len(ve.Issues))
	}
}

func TestParseUpdateAllowsPartialFields(t *testing.T) {
	u, err := ParseUpdate([]byte(`{"enabled":false,"confirmEntryChange":true}`))
	if err != nil {
		t.Fatalf("ParseUpdate() error = %v", err)
	}
	if u.Enabled || !u.ConfirmEntryChange {
		t.Fatalf("unexpected update: %+v", u)
	}
	if !u.EnabledSet || u.ModeSet || u.HideHopsFromSubSet || u.AutoProfileSet || u.EntryPolicySet {
		t.Fatalf("absent fields marked present: %+v", u)
	}
	if u.HopsSet || u.PositionsSet || u.DirectionsSet {
		t.Fatalf("absent topology fields marked present: %+v", u)
	}
}

func TestParseUpdateTracksPresence(t *testing.T) {
	u, err := ParseUpdate([]byte(`{"enabled":false,"entryPolicyId":null}`))
	if err != nil {
		t.Fatalf("ParseUpdate() error = %v", err)
	}
	if !u.EnabledSet || !u.EntryPolicySet || u.Enabled {
		t.Fatalf("presence/defaults lost: %+v", u)
	}
	if u.HopsSet || u.PositionsSet || u.DirectionsSet {
		t.Fatalf("topology fields unexpectedly present: %+v", u)
	}
}

func TestParseRejectsNullArraysAndTrailingJSON(t *testing.T) {
	for _, body := range []string{`{"name":"x","hops":null}`, `{"name":"x","hops":[]} {}`} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Fatalf("Parse(%s) error = nil", body)
		}
	}
}
