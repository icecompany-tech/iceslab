package xray

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestScopedDenialRequiresExplicitIdentities(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	for _, a := range []dto.NodePolicyAction{
		{Kind: "block-users"},
		{Kind: "block-users", Users: []string{}},
		{Kind: "block-users", Users: []string{id, ""}},
		{Kind: "block-users", Users: []string{"regexp:.*"}},
		{Kind: "block-users", Users: []string{"00000000-0000-0000-0000-000000000000"}},
		{Kind: "block-users", Users: []string{id}, Exit: "direct"},
	} {
		if _, err := buildPolicyRules([]dto.NodePolicyRule{{Action: a}}); err == nil {
			t.Fatal("unsafe denial accepted")
		}
	}
	rules, err := buildPolicyRules([]dto.NodePolicyRule{{Action: dto.NodePolicyAction{Kind: "block-users", Users: []string{id}}}})
	if err != nil || len(rules) != 1 {
		t.Fatal("scoped denial refused")
	}
	rule := rules[0].(map[string]any)
	users, ok := rule["user"].([]string)
	if !ok || len(users) != 1 || users[0] != id || rule["outboundTag"] != "blocked" {
		t.Fatal("denial lost its scope")
	}
}
