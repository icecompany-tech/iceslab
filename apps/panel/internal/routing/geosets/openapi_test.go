package geosets

import (
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

func TestWriteOpenAPIRequestBodies(t *testing.T) {
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("geo", "test")
	cfg.CreateHooks = nil
	api := humago.New(mux, cfg)
	group := huma.NewGroup(api)
	RegisterWrites(group, api, NewWriter(nil, WriteHooks{}))

	paths := api.OpenAPI().Paths
	jsonBody := func(path, method string) *huma.RequestBody {
		t.Helper()
		var op *huma.Operation
		switch method {
		case http.MethodPost:
			op = paths[path].Post
		case http.MethodPatch:
			op = paths[path].Patch
		default:
			op = paths[path].Put
		}
		if op == nil || op.RequestBody == nil {
			t.Fatalf("%s %s has no request body", method, path)
		}
		if !op.RequestBody.Required || op.RequestBody.Content["application/json"] == nil {
			t.Fatalf("%s %s is not a required JSON body", method, path)
		}
		return op.RequestBody
	}

	create := jsonBody("/api/geo-sets", http.MethodPost).Content["application/json"].Schema
	if got := create.Required; len(got) != 3 || got[0] != "name" || got[1] != "kind" || got[2] != "source" {
		t.Fatalf("create required fields: %v", got)
	}
	if name := create.Properties["name"]; name == nil || name.MaxLength == nil || *name.MaxLength != 32 || name.Pattern != `^[a-z0-9-]{1,32}$` {
		t.Fatalf("create name schema: %#v", create.Properties["name"])
	}
	source := create.Properties["source"]
	if source == nil || len(source.OneOf) != 2 {
		t.Fatalf("source sha conditional: %#v", source)
	}
	manualSHA := false
	for _, branch := range source.OneOf {
		if branch.Properties["sha256Source"] != nil && len(branch.Properties["sha256Source"].Enum) == 1 && branch.Properties["sha256Source"].Enum[0] == "manual" {
			manualSHA = len(branch.Required) == 4 && branch.Properties["sha256"] != nil && branch.Properties["sha256"].Pattern == `^[a-fA-F0-9]{64}$`
		}
	}
	if !manualSHA {
		t.Fatal("manual source does not require a 64-hex sha256")
	}
	patch := jsonBody("/api/geo-sets/{id}", http.MethodPatch).Content["application/json"].Schema
	if len(patch.Required) != 0 || patch.Properties["name"] == nil || patch.Properties["refreshHours"] == nil {
		t.Fatal("patch schema lost optional fields")
	}
	if name := patch.Properties["name"]; name.MaxLength == nil || *name.MaxLength != 32 || name.Pattern != `^[a-z0-9-]{1,32}$` {
		t.Fatalf("patch name schema: %#v", name)
	}
	if len(patch.OneOf) != 2 {
		t.Fatalf("patch sha conditional: %#v", patch)
	}
	for _, branch := range patch.OneOf {
		if branch.Properties["sha256Source"] != nil && len(branch.Properties["sha256Source"].Enum) == 1 && branch.Properties["sha256Source"].Enum[0] == "manual" {
			if len(branch.Required) != 2 || branch.Properties["sha256"] == nil || branch.Properties["sha256"].Pattern != `^[a-fA-F0-9]{64}$` {
				t.Fatal("patch manual source does not require a 64-hex sha256")
			}
		}
	}
	rollout := jsonBody("/api/geo-sets/{id}/rollout", http.MethodPost).Content["application/json"].Schema
	if len(rollout.Required) != 1 || rollout.Required[0] != "version" {
		t.Fatalf("rollout required fields: %v", rollout.Required)
	}

	for _, tc := range []struct {
		path string
		file bool
	}{
		{path: "/api/geo-sets/upload", file: true},
		{path: "/api/geo-sets/{id}/file", file: false},
	} {
		op := paths[tc.path]
		var operation *huma.Operation
		if tc.file {
			operation = op.Post
		} else {
			operation = op.Put
		}
		if operation == nil || operation.RequestBody == nil || !operation.RequestBody.Required {
			t.Fatalf("%s has no required multipart body", tc.path)
		}
		media := operation.RequestBody.Content["multipart/form-data"]
		if media == nil || media.Schema == nil || media.Schema.Properties["file"].Format != "binary" {
			t.Fatalf("%s is missing binary multipart file schema", tc.path)
		}
		if tc.file {
			if len(media.Schema.Required) != 3 || media.Schema.Properties["name"] == nil || media.Schema.Properties["kind"] == nil {
				t.Fatal("upload schema does not require file metadata")
			}
			name := media.Schema.Properties["name"]
			if name.MaxLength == nil || *name.MaxLength != 32 || name.Pattern != `^[a-z0-9-]{1,32}$` || media.Schema.Properties["sha256"].Pattern != `^[a-fA-F0-9]{64}$` {
				t.Fatal("upload schema has weak name or sha256 validation")
			}
		} else if len(media.Schema.Required) != 1 || media.Schema.Required[0] != "file" {
			t.Fatal("replacement schema does not require only file")
		} else if media.Schema.Properties["sha256"] == nil || media.Schema.Properties["sha256"].Pattern != `^[a-fA-F0-9]{64}$` {
			t.Fatal("replacement schema has weak sha256 validation")
		}
	}
}
