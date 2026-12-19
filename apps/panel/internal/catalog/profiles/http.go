package profiles

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type oneInput struct {
	ID string `path:"id"`
}

type hostFieldsBody struct {
	Fields map[string]Field `json:"fields"`
}

type hostFieldsOutput struct {
	Body hostFieldsBody
}

// Register adds the routes, at the old addresses.
func Register(api huma.API, r *Reader) {
	huma.Register(api, huma.Operation{
		OperationID: "getProfileHostFields",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/host-fields",
		Summary:     "Which host fields mean anything for the profile, and what each inherits",
		Tags:        []string{"profiles"},
	}, func(ctx context.Context, in *oneInput) (*hostFieldsOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		fields, err := r.HostFields(ctx, id)
		if rf := (*kernel.Refusal)(nil); errors.As(err, &rf) && rf.Code == CodeNotFound {
			return nil, httpjson.MissingID("Profile", in.ID)
		}
		if err != nil {
			return nil, err
		}
		return &hostFieldsOutput{Body: hostFieldsBody{Fields: fields}}, nil
	})
}
