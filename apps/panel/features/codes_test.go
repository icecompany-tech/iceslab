package features_test

import (
	"os"
	"strings"
	"testing"
)

// cardRefusals are the refusal codes of the module cards whose contexts have code in
// Go (docs/arch/spec/modules/*.md, «Отказы»). Codex, rule 20: each code has a
// scenario. A card moving to Go adds its codes here.
func cardRefusals() map[string][]string {
	return map[string][]string{
		// subscription.md, «Отказы» (Выдача, C1). FORBIDDEN by every reason.
		"subscription": {
			"RATE_LIMIT", "UNKNOWN_CLIENT", "UNKNOWN_FORMAT", "SUBSCRIPTION_PROTOCOL_UNKNOWN",
			"TEMPLATE_NOT_FOR_FORMAT", "TEMPLATE_NOT_FOUND", "HWID_LIMIT", "SUBSCRIPTION_PROTOCOL_EMPTY",
			"SUBSCRIPTION_NODE_UNKNOWN", "NOT_FOUND",
			"REVOKED", "DISABLED", "EXPIRED", "LIMITED",
		},
	}
}

func TestEveryRefusalOfACardHasAScenario(t *testing.T) {
	var all strings.Builder
	for _, path := range featureFiles(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(raw)
	}
	text := all.String()
	for card, codes := range cardRefusals() {
		for _, code := range codes {
			if !strings.Contains(text, `"`+code+`"`) && !strings.Contains(text, "| "+code+" ") {
				t.Errorf("%s.md: refusal %s has no scenario", card, code)
			}
		}
	}
}
