package contract

import (
	"encoding/json"
	"testing"
)

func TestGREApplyCapabilityRequiresExplicitAgentSupport(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		tunnel, apply, renewal bool
	}{
		{"old tunnel", true, false, false},
		{"apply without tunnel", false, true, true},
		{"old apply without renewal", true, true, false},
		{"renewal without apply", true, false, true},
		{"complete report", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := (PollHealth{GRETunnelV1: tc.tunnel, GREApplyV1: tc.apply, GRERenewalV1: tc.renewal}).inventory()
			if err != nil {
				t.Fatal(err)
			}
			f := ParseCascadeCapability(raw)
			wantApply := tc.tunnel && tc.apply
			wantRenewal := wantApply && tc.renewal
			if f.GRETunnelV1 != tc.tunnel || f.GREApplyV1 != wantApply || f.GRERenewalV1 != wantRenewal {
				t.Fatalf("unexpected GRE facts: %+v", f)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["greApplyV1"]; ok != wantApply {
				t.Fatal("inventory exposed an uncertified apply capability")
			}
			if _, ok := fields["greRenewalV1"]; ok != wantRenewal {
				t.Fatal("inventory exposed an uncertified renewal capability")
			}
		})
	}
}
