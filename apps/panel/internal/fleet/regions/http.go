// Package regions serves the admin region directory.
package regions

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// ListPath is the public address of the region directory.
const ListPath = "/api/regions"

type reader interface {
	List(context.Context) ([]fleet.Region, error)
}

type listOutput struct {
	Body struct {
		Regions []fleet.Region `json:"regions"`
	}
}

// Register adds the authenticated region listing.
func Register(api huma.API, store reader) {
	huma.Register(api, huma.Operation{
		OperationID: "listRegions",
		Method:      http.MethodGet,
		Path:        ListPath,
		Summary:     "List regions and their node counts",
		Tags:        []string{"regions"},
	}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		rows, err := store.List(ctx)
		if err != nil {
			return nil, httpjson.Refused(http.StatusInternalServerError, kernel.Refuse("INTERNAL_ERROR", "Internal server error"))
		}
		out := &listOutput{}
		out.Body.Regions = rows
		return out, nil
	})
}
