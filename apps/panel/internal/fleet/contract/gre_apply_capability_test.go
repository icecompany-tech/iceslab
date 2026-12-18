package contract

import (
	"encoding/json"
	"testing"
)

func TestGREApplyCapabilityRequiresExplicitAgentSupport(t *testing.T) {
	for _, tc := range []struct {
		name                string
		tunnel, apply, want bool
	}{
		{"old tunnel", true, false, false},
		{"apply without tunnel", false, true, false},
		{"complete report", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := (PollHealth{GRETunnelV1: tc.tunnel, GREApplyV1: tc.apply}).inventory()
			if err != nil {
				t.Fatal(err)
			}
			f := ParseCascadeCapability(raw)
			if f.GRETunnelV1 != tc.tunnel || f.GREApplyV1 != tc.want {
				t.Fatalf("unexpected GRE facts: %+v", f)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["greApplyV1"]; ok != tc.want {
				t.Fatal("inventory exposed an uncertified apply capability")
			}
		})
	}
}
