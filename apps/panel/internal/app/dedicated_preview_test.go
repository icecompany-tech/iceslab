package app

import (
	"encoding/json"
	"testing"
)

func TestDedicatedPreviewOperatorOpenAPI(t *testing.T) {
	const path = "/api/product-access/dedicated-nodes/{id}/preview"
	spec, err := OperatorOpenAPI("test")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string                `json:"operationId"`
			Security    []map[string][]string `json:"security"`
			Responses   map[string]struct {
				Content map[string]json.RawMessage `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	if ops := doc.Paths[path]; len(ops) != 1 || ops["get"].OperationID != "getDedicatedNodePreview" {
		t.Fatal("the dedicated node preview must expose just the read operation")
	}
	get := doc.Paths[path]["get"]
	if len(get.Security) != 1 || len(get.Security[0]) != 1 || get.Security[0]["OperatorCookie"] == nil {
		t.Error("preview must declare only operator cookie authentication")
	}
	for _, code := range []string{"400", "401", "403", "404", "429", "500", "503"} {
		content := get.Responses[code].Content
		if len(content) != 1 || len(content["application/json"]) == 0 {
			t.Errorf("missing JSON error for %s", code)
		}
	}
}
