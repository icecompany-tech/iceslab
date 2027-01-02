package namedoutbounds

import (
	"context"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
)

func RegisterWrites(api huma.API, w *Writer) {
	edits.Register(api, edits.Routes[public]{Path: "named-outbounds", Item: "NamedOutbound",
		Body: func(create bool) *huma.Schema {
			s := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{"name": {Type: "string", MinLength: new(1), MaxLength: new(64), Pattern: `^[a-z0-9][a-z0-9-]*$`}, "type": {Type: "string", Enum: []any{"vless", "socks", "freedom", "blackhole"}}, "countryCode": {Type: "string", Nullable: true, Pattern: `^[A-Za-z]{2}$`}, "config": {Type: "object", AdditionalProperties: true}}, AdditionalProperties: false}
			if create {
				s.Required = []string{"name", "type"}
			}
			return s
		},
		Save: func(ctx context.Context, id *uuid.UUID, raw string, c *edits.Input) (public, error) {
			in, err := parseEdit(ctx, c, id == nil)
			if err != nil {
				return public{}, err
			}
			return w.save(ctx, id, raw, in)
		}, Remove: w.remove,
	})
}
