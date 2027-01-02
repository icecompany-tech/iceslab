package panelsettings

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestValidatedPanelEdits(t *testing.T) {
	var body map[string]any
	raw := `{"subscriptionProfileTitle":null,"brandName":"Бренд","subscriptionPublicHost":"https://edge.test:443","subscriptionSupportUrl":"https://пример.рф/путь","subscriptionPageApps":["happ","happ","outline"],"subscriptionDeadTexts":{"expired":{"ru":"истёк","fr":"omit"},"unknown":{}},"subscriptionCustomDomainLists":{"direct":["test.invalid"],"ignored":true},"unknown":true}`
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	edits, err := parseEdits(body)
	if err != nil || len(edits) != 7 || edits[0].Key != "brandName" || edits[1].Key != "subscriptionProfileTitle" {
		t.Fatalf("input order or fields: %v %v", edits, err)
	}
	got := make(map[string]string)
	for _, e := range edits {
		got[e.Key] = string(e.Value)
	}
	if got["subscriptionProfileTitle"] != "null" || got["subscriptionPageApps"] != `["happ","outline"]` || got["subscriptionDeadTexts"] != `{"expired":{"ru":"истёк"}}` || got["subscriptionCustomDomainLists"] != `{"direct":["test.invalid"]}` || !strings.Contains(got["subscriptionSupportUrl"], "xn--") {
		t.Fatalf("normalization: %+v", got)
	}
	for _, bad := range []any{
		nil, map[string]any{"brandName": ""}, map[string]any{"subscriptionEntryPoolSize": "1"}, map[string]any{"subscriptionDeadTexts": map[string]any{"limited": map[string]any{"ru": strings.Repeat("аб", 201)}}}, map[string]any{"subscriptionDefaultFormat": "wgconf"}, map[string]any{"subscriptionSupportUrl": "file:///path"}, map[string]any{"subscriptionPublicHost": "node.test:65536"},
	} {
		edits, err := parseEdits(bad)
		var ans *httpjson.Answer
		if len(edits) != 0 || !errors.As(err, &ans) || ans.Status != 400 {
			t.Errorf("invalid settings accepted %v", bad)
		}
	}
}
