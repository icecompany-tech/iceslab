package panelsettings

import (
	"context"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
)

func TestRegisterEditDocumentsSettingsRequestBody(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("panel-settings-openapi", "test"))
	RegisterEdit(api, func(context.Context, []appsettings.Edit) error { return nil })

	op := api.OpenAPI().Paths["/api/settings"].Put
	if op == nil || op.RequestBody == nil || !op.RequestBody.Required {
		t.Fatal("settings update operation has no required request body")
	}
	schema := op.RequestBody.Content["application/json"].Schema
	if schema == nil || schema.Type != "object" {
		t.Fatalf("settings request schema=%#v", schema)
	}
	if len(schema.Required) != 0 {
		t.Fatalf("partial settings update unexpectedly requires fields: %v", schema.Required)
	}
	for _, name := range editableKeys() {
		if schema.Properties[name] == nil {
			t.Fatalf("settings field %q missing from request schema", name)
		}
	}
	if got := schema.Properties["subscriptionUpdateIntervalHours"]; got.Minimum == nil || *got.Minimum != 1 || got.Maximum == nil || *got.Maximum != 168 {
		t.Fatalf("interval bounds=%#v", got)
	}
	if got := schema.Properties["subscriptionEntryPoolSize"]; got.Minimum == nil || *got.Minimum != 0 || got.Maximum == nil || *got.Maximum != 64 {
		t.Fatalf("entry pool bounds=%#v", got)
	}
	if got := schema.Properties["subscriptionCustomRoutingRules"]; got.MaxItems == nil || *got.MaxItems != 50 {
		t.Fatalf("routing rule bound=%#v", got)
	}
	if got := schema.Properties["subscriptionDeadTexts"]; got.Nullable != true || got.Properties["expired"] == nil || got.Properties["limited"] == nil || got.Properties["disabled"] == nil {
		t.Fatalf("dead text schema=%#v", got)
	}
}
