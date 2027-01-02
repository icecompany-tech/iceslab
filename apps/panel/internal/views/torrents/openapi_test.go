package torrents

import (
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

func TestTorrentSettingsOpenAPIRequestBodyMatchesParser(t *testing.T) {
	api := humago.New(http.NewServeMux(), huma.DefaultConfig("torrents-openapi", "test"))
	Register(api, api, nil)
	op := api.OpenAPI().Paths["/api/torrents/settings"].Put
	if op == nil || op.RequestBody == nil || !op.RequestBody.Required {
		t.Fatal("torrent settings has no required request body")
	}
	schema := op.RequestBody.Content["application/json"].Schema
	if schema == nil || schema.AdditionalProperties != false {
		t.Fatal("torrent settings body is not a closed object")
	}
	want := []string{"recording", "retentionDays", "threshold", "windowHours", "action"}
	if len(schema.Required) != len(want) {
		t.Fatalf("required fields=%v", schema.Required)
	}
	for i, key := range want {
		if schema.Required[i] != key || schema.Properties[key] == nil {
			t.Fatalf("required field %q missing", key)
		}
	}
	if got := schema.Properties["windowHours"].Enum; len(got) != 2 || got[0] != 1 || got[1] != 24 {
		t.Fatalf("window hours enum=%v", got)
	}
	if schema.Properties["confirmAutoDisable"] == nil || schema.Properties["confirmAutoDisable"].Type != "boolean" {
		t.Fatal("optional confirmation flag missing")
	}
}
