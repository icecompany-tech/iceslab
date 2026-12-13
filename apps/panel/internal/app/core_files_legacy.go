package app

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

type legacyCoreFileInput struct {
	SHA   string `path:"sha"`
	Token string `path:"token"`
}

type legacyCoreFileOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         struct {
		Error string `json:"error"`
	}
}

// registerLegacyCoreFiles keeps already-issued installer URLs safe after the
// legacy file endpoint was removed. The path parameters are deliberately not
// read or reflected: clients must obtain fresh installation data.
func registerLegacyCoreFiles(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID:   "legacyCoreFile",
		Method:        http.MethodGet,
		Path:          "/api/internal/core-files/{sha}/{token}",
		DefaultStatus: http.StatusGone,
	}, func(context.Context, *legacyCoreFileInput) (*legacyCoreFileOutput, error) {
		out := &legacyCoreFileOutput{CacheControl: "no-store"}
		out.Body.Error = "FRESH_INSTALL_DATA_REQUIRED"
		return out, nil
	})
}
