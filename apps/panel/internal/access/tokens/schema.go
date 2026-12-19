package tokens

import (
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
)

// Keep the registered handler on the original operation. Middleware has already
// consumed its JSON stream when readEdit validates the parsed body.
func documentTokenWrite(op *huma.Operation, create bool) *huma.Operation {
	ids, _ := auth.SelectableOperations()
	operations := make([]any, len(ids))
	for i, id := range ids {
		operations[i] = id
	}
	fields := map[string]*huma.Schema{
		"name":       {Type: "string", MinLength: new(1), MaxLength: new(64), Description: "The trimmed name must contain 1 to 64 UTF-16 code units."},
		"scopes":     {Type: "array", MinItems: new(1), MaxItems: new(32), Items: &huma.Schema{Type: "string", MaxLength: new(64), Description: "A supported token scope."}},
		"operations": {Type: "array", Nullable: true, UniqueItems: true, MaxItems: new(len(ids)), Items: &huma.Schema{Type: "string", MaxLength: new(128), Enum: operations}},
	}
	body := &huma.Schema{Type: "object", Properties: fields}
	if create {
		body.Required = []string{"name"}
		body.DependentRequired = map[string][]string{"operations": {"scopes"}}
	} else {
		fields["expectedRevision"] = &huma.Schema{Type: "integer", Minimum: new(1.0)}
		body.Required = []string{"expectedRevision"}
		body.AdditionalProperties = false
		body.MinProperties = new(2)
	}
	documented := *op
	documented.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: body}}}
	return &documented
}
