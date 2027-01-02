package contract

import (
	"encoding/json"
	"testing"
)

func TestGRETunnelCapabilityRequiresExplicitHealthField(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{"{\"cores\":[]}", false},
		{"{\"greTunnelV1\":false,\"cores\":[]}", false},
		{"{\"greTunnelV1\":true,\"cores\":[]}", true},
	} {
		var health PollHealth
		if err := json.Unmarshal([]byte(tc.body), &health); err != nil {
			t.Fatal(err)
		}
		raw, err := health.inventory()
		if err != nil {
			t.Fatal(err)
		}
		if got := cascadeCapability("synthetic", raw, nil).GRETunnelV1; got != tc.want {
			t.Fatalf("GRE capability = %t; want %t", got, tc.want)
		}
	}
}
