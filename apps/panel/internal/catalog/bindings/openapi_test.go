package bindings

import (
	"net/http"
	"regexp"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

func TestBindingOpenAPIRequestBodiesMatchParsers(t *testing.T) {
	api := humago.New(http.NewServeMux(), huma.DefaultConfig("bindings-openapi", "test"))
	RegisterCreate(api, nil)
	RegisterUpdate(api, nil)

	create := api.OpenAPI().Paths["/api/bindings"].Post.RequestBody.Content["application/json"].Schema
	if create == nil || len(create.Required) != 3 {
		t.Fatalf("create schema required=%v", create)
	}
	for _, key := range []string{"profileId", "nodeId", "port"} {
		if create.Properties[key] == nil {
			t.Fatalf("create schema missing %q", key)
		}
	}
	hostPattern := regexp.MustCompile(create.Properties["publicHost"].Pattern)
	if create.Properties["enabled"].Default != true || !hostPattern.MatchString("") || !hostPattern.MatchString("edge.example") || hostPattern.MatchString("bad host") {
		t.Fatal("create schema lost parser defaults or host validation")
	}
	if create.AdditionalProperties == false {
		t.Fatal("create parser ignores unknown fields, but schema closes the object")
	}

	update := api.OpenAPI().Paths["/api/bindings/{id}"].Put.RequestBody.Content["application/json"].Schema
	if update == nil || len(update.Required) != 0 {
		t.Fatalf("update schema required=%v", update.Required)
	}
	for _, key := range []string{"port", "publicHost", "publicPort", "overrides", "enabled"} {
		if update.Properties[key] == nil {
			t.Fatalf("update schema missing %q", key)
		}
	}
	if !update.Properties["publicHost"].Nullable || !update.Properties["publicPort"].Nullable || !update.Properties["overrides"].Nullable {
		t.Fatal("update schema lost nullable clear semantics")
	}
	if !regexp.MustCompile(update.Properties["publicHost"].Pattern).MatchString("") {
		t.Fatal("update schema does not allow empty host used to clear the value")
	}
	if update.AdditionalProperties == false {
		t.Fatal("update parser ignores unknown fields, but schema closes the object")
	}
}
