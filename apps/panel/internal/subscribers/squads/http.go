package squads

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type listBody struct {
	Squads []Squad `json:"squads"`
}

type listOutput struct {
	Body listBody
}

type oneInput struct {
	ID string `path:"id"`
}

type oneOutput struct {
	Body Squad
}

// Register adds the module's routes.
func Register(api huma.API, s *Service) {
	huma.Register(api, huma.Operation{
		OperationID: "listSquads",
		Method:      http.MethodGet,
		Path:        "/api/squads",
		Summary:     "The squads in panel display order",
		Tags:        []string{"squads"},
	}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		squads, err := s.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &listOutput{}
		out.Body.Squads = squads
		return out, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getSquad",
		Method:      http.MethodGet,
		Path:        "/api/squads/{id}",
		Summary:     "One squad",
		Tags:        []string{"squads"},
	}, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		// Permissive: the seeded All squad's id has no version digit.
		id, refusal := httpjson.ParsePermissiveUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		squad, err := s.Get(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == CodeNotFound {
			return nil, httpjson.MissingID("Squad", in.ID)
		}
		if err != nil {
			return nil, err
		}
		return &oneOutput{Body: squad}, nil
	})
}
