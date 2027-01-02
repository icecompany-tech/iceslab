package users

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type ActionWriter interface {
	ResetTraffic(context.Context, uuid.UUID) (User, error)
	RevokeSubscription(context.Context, uuid.UUID) (User, error)
	RotateSubscription(context.Context, uuid.UUID) (User, error)
}

// RegisterActions uses the same operator authentication and body
// parser as PUT. The actions take the user ID from the route alone.
func RegisterActions(api huma.API, writer ActionWriter) {
	register := func(operationID, path, summary string, change func(context.Context, uuid.UUID) (User, error)) {
		huma.Register(api, huma.Operation{
			OperationID: operationID, Method: "POST", Path: path, Tags: []string{"users"}, Summary: summary,
		}, func(ctx context.Context, in *oneInput) (*userOutput, error) {
			id, refusal := pathID(in.ID)
			if refusal != nil {
				return nil, refusal
			}
			user, err := change(ctx, id)
			if errors.Is(err, ErrMembershipUserNotFound) {
				return nil, httpjson.MissingID("User", in.ID)
			}
			if err != nil {
				return nil, maskedUpdateError()
			}
			return &userOutput{Body: user}, nil
		})
	}
	register("resetUserTraffic", "/api/users/{id}/reset-traffic", "Reset the user's traffic counter", writer.ResetTraffic)
	register("revokeSubscription", "/api/users/{id}/revoke", "Revoke the current subscription link", writer.RevokeSubscription)
	register("rotateSubscription", "/api/users/{id}/rotate-subscription", "Issue a new subscription link", writer.RotateSubscription)
}
