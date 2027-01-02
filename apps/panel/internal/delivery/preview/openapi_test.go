package preview

import (
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestDraftPreviewOpenAPIRequestBodyMatchesParser(t *testing.T) {
	api := humago.New(http.NewServeMux(), huma.DefaultConfig("preview-openapi", "test"))
	protected := huma.NewGroup(api)
	Register(protected, api, nil)
	op := api.OpenAPI().Paths[issuePath].Post
	if op == nil || op.RequestBody == nil || !op.RequestBody.Required {
		t.Fatal("draft preview has no required request body")
	}
	schema := op.RequestBody.Content["application/json"].Schema
	if schema == nil || schema.Type != "object" {
		t.Fatal("draft preview body is not an object")
	}
	for _, key := range []string{"state", "lang", "draft"} {
		if schema.Properties[key] == nil {
			t.Fatalf("draft preview schema missing %q", key)
		}
	}
	if got := schema.Properties["state"].Enum; len(got) != 5 || got[0] != "active" || got[4] != "disabled" {
		t.Fatalf("state enum=%v", got)
	}
	draft := schema.Properties["draft"]
	if draft.Nullable || draft.AdditionalProperties != false || draft.Properties[keyTitle] == nil || draft.Properties[keyLocale] == nil || draft.Properties[keyApps] == nil || draft.Properties[keyDead] == nil {
		t.Fatal("draft schema does not match editable fields")
	}
	if got := draft.Properties[keyTitle].MaxLength; got == nil || *got != 128 {
		t.Fatalf("title max length=%v", got)
	}
	if got := draft.Properties[keyApps].MaxItems; got == nil || *got != len(snapshot.PageAppIDs()) {
		t.Fatalf("apps max items=%v", got)
	}
}
