package profilehistory

import (
	"context"
	"errors"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type editInput struct {
	ID string `path:"id"`
}
type updateOutput struct{ Body profilecreate.Profile }

// RegisterUpdate requires the standard operator group with ParseBody, resource
// scopes, and its response redaction transformer for restricted tokens.
func RegisterUpdate(api huma.API, s *Store, deps UpdateDependencies) {
	props := map[string]*huma.Schema{"name": {Type: "string"}, "description": {Type: "string", Nullable: true}, "engine": {Type: "string", Nullable: true}, "awgProtocol": {Type: "integer", Nullable: true}, "enabled": {Type: "boolean"}, "config": {}, "revisionSource": {Type: "string"}}
	huma.Register(api, huma.Operation{OperationID: "updateProfile", Method: "PUT", Path: "/api/profiles/{id}", Summary: "Update the operator settings of a profile", Tags: []string{"profiles"}, RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object", Properties: props}}}}}, func(ctx context.Context, in *editInput) (*updateOutput, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		v, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, refusal(errors.New("body parser unavailable"))
		}
		ed, e := profileinput.ParseEdit(v)
		if e != nil {
			return nil, editFailure(e)
		}
		var source *string
		if o, ok := v.(map[string]any); ok {
			if t, ok := o["revisionSource"].(string); ok {
				switch t {
				case "form", "console", "recipe", "import":
					source = &t
				}
			}
		}
		out, e := s.Update(ctx, deps, id, ed, actorOf(ctx), source, kernel.RestrictedReply(ctx))
		if e != nil {
			return nil, editFailure(e)
		}
		return &updateOutput{Body: out}, nil
	})
}
