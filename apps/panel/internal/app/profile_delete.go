package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type profileDeleter interface {
	Delete(context.Context, uuid.UUID) error
}

type profileDeleteInput struct {
	ID string `path:"id"`
}

// registerDeleteProfile exposes the existing profile deletion contract. Wiring
// the transactional writer into the authenticated operator group remains an
// app-stand concern.
func registerDeleteProfile(api huma.API, w profileDeleter) {
	huma.Register(api, huma.Operation{
		OperationID:   "deleteProfile",
		Method:        http.MethodDelete,
		Path:          "/api/profiles/{id}",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"profiles"},
	}, func(ctx context.Context, in *profileDeleteInput) (*struct{}, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		if err := w.Delete(ctx, id); errors.Is(err, profilecreate.ErrProfileNotFound) {
			return nil, httpjson.MissingID("Profile", in.ID)
		} else if err != nil {
			var denied *kernel.Refusal
			if errors.As(err, &denied) {
				return nil, httpjson.Refused(http.StatusConflict, denied)
			}
			return nil, &httpjson.Answer{Status: http.StatusInternalServerError, Body: map[string]any{
				"error": "INTERNAL_ERROR", "message": "Internal server error",
			}}
		}
		return nil, nil
	})
}
