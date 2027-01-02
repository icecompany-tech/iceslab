package app

import (
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

func TestHostWriteOpenAPIRequestBodiesMatchParser(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("hosts-openapi", "test"))
	registerCreateHost(api, nil)
	registerUpdateHost(api, nil)

	paths := api.OpenAPI().Paths
	create := paths["/api/hosts"].Post
	update := paths["/api/hosts/{id}"].Put
	if create == nil || create.RequestBody == nil || !create.RequestBody.Required {
		t.Fatal("create host operation has no required body")
	}
	if update == nil || update.RequestBody == nil || !update.RequestBody.Required {
		t.Fatal("update host operation has no required body")
	}
	createSchema := create.RequestBody.Content["application/json"].Schema
	updateSchema := update.RequestBody.Content["application/json"].Schema
	if createSchema == nil || updateSchema == nil {
		t.Fatal("host operations are missing JSON schemas")
	}
	if len(createSchema.AnyOf) != 2 || len(createSchema.AnyOf[0].Required) != 1 || createSchema.AnyOf[0].Required[0] != "bindingId" || len(createSchema.AnyOf[1].Required) != 3 {
		t.Fatalf("create alternatives=%#v", createSchema.AnyOf)
	}
	for _, name := range []string{"bindingId", "profileId", "nodeId", "port", "remark", "priority", "enabled", "addressOverride", "portOverride", "sniOverride", "hostHeaderOverride", "pathOverride", "fingerprintOverride", "alpn", "allowInsecure", "securityLayer", "disableForFormats", "serverDescription", "isHidden"} {
		if createSchema.Properties[name] == nil {
			t.Fatalf("create field %q missing", name)
		}
	}
	for _, name := range []string{"portMove", "confirmSharedPort", "remark", "priority", "enabled", "port", "addressOverride", "portOverride", "sniOverride", "hostHeaderOverride", "pathOverride", "fingerprintOverride", "alpn", "allowInsecure", "securityLayer", "disableForFormats", "serverDescription", "isHidden"} {
		if updateSchema.Properties[name] == nil {
			t.Fatalf("update field %q missing", name)
		}
	}
	if updateSchema.Properties["bindingId"] != nil || updateSchema.Properties["profileId"] != nil || updateSchema.Properties["nodeId"] != nil {
		t.Fatal("update schema exposes create-only binding selectors")
	}
	port := createSchema.Properties["port"]
	if port.Minimum == nil || *port.Minimum != 1 || port.Maximum == nil || *port.Maximum != 65535 {
		t.Fatalf("port bounds=%#v", port)
	}
	move := updateSchema.Properties["portMove"]
	if len(move.Enum) != 2 || move.Enum[0] != "host" || move.Enum[1] != "binding" {
		t.Fatalf("port move enum=%v", move.Enum)
	}
	fingerprint := createSchema.Properties["fingerprintOverride"]
	if !fingerprint.Nullable || len(fingerprint.Enum) != 8 || fingerprint.Enum[7] != nil {
		t.Fatalf("fingerprint schema=%#v", fingerprint)
	}
	formats := createSchema.Properties["disableForFormats"]
	if got := formats.Items.Enum; len(got) != 17 || formats.Items.MaxLength != nil {
		t.Fatalf("format enum length=%d", len(got))
	}
}
