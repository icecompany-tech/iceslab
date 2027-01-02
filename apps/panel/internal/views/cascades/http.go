package cascades

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type oneInput struct {
	ID string `path:"id"`
}

type statusOutput struct{ Body Status }

type readService interface {
	Status(context.Context, uuid.UUID) (Status, error)
}

// Register adds the route, at the old address.
func Register(api huma.API, v readService) {
	huma.Register(api, huma.Operation{
		OperationID: "getCascadeStatus", Method: http.MethodGet, Path: "/api/cascades/{id}/status",
		Summary: "Whether every node of the cascade took its last save", Tags: []string{"cascades"},
	}, func(ctx context.Context, in *oneInput) (*statusOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		s, err := v.Status(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == CodeNotFound {
			return nil, httpjson.MissingID("Cascade", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("read cascade status: %w", err)
		}
		return &statusOutput{Body: s}, nil
	})
}
