package routingpresets

import (
	"context"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

type listBody struct {
	Presets []Preset `json:"presets"`
}

type listOutput struct {
	Body listBody
}

// Register adds the module's routes.
func Register(api huma.API, s *Service) {
	huma.Register(api, huma.Operation{
		OperationID: "listRoutingPresets",
		Method:      http.MethodGet,
		Path:        "/api/routing-presets",
		Summary:     "The device routing presets, built-in and the operator's",
		Tags:        []string{"routing-presets"},
	}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		presets, err := s.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &listOutput{}
		out.Body.Presets = presets
		return out, nil
	})
}

// RegisterWrites adds the device preset editor to the operator group.
func RegisterWrites(api huma.API, w *Writer) {
	edits.Register(api, edits.Routes[Preset]{Path: "routing-presets", Item: "RoutingPreset", CheckID: checkBuiltin,
		Body: func(create bool) *huma.Schema {
			text := &huma.Schema{Type: "string", MinLength: new(1), MaxLength: new(253)}
			rule := &huma.Schema{Type: "object", Required: []string{"action", "match"}, Properties: map[string]*huma.Schema{"match": {Type: "array", MinItems: new(1), MaxItems: new(256), Items: text}, "action": {Type: "string", Enum: []any{"direct", "block", "proxy"}}, "note": {Type: "string", MaxLength: new(200)}}}
			s := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{"name": {Type: "string", MinLength: new(1), MaxLength: new(64)}, "rules": {Type: "array", MaxItems: new(256), Items: rule}}}
			if create {
				s.Required = []string{"name", "rules"}
			}
			return s
		},
		Save: func(ctx context.Context, id *uuid.UUID, raw string, c *edits.Input) (Preset, error) {
			in, err := parseEdit(c, id == nil)
			if err != nil {
				return Preset{}, err
			}
			return w.save(ctx, id, raw, in)
		}, Remove: w.remove,
	})
}
