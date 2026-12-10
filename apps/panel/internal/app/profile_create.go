package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func (*operatorWriters) AttachToAll(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := subscribers.AttachToAll(ctx, tx, id); err != nil {
		return fmt.Errorf("attach new profile to default squad: %w", err)
	}
	return nil
}
func (w *operatorWriters) EnqueueProfileCreated(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := w.notifications.EnqueueProfileCreated(ctx, tx, id); err != nil {
		return fmt.Errorf("enqueue profile notification: %w", err)
	}
	return nil
}

type profileCreator interface {
	Create(context.Context, profileinput.Create, profilecreate.Metadata) (profilecreate.Profile, error)
}
type profileCreateReply struct{ Body profilecreate.Profile }

func registerCreateProfile(api huma.API, w profileCreator) {
	op := huma.Operation{OperationID: "createProfile", Method: http.MethodPost, Path: "/api/profiles", DefaultStatus: 201, Summary: "Create a profile and its initial revision", Tags: []string{"profiles"}}
	schema := &huma.Schema{Type: "object", Required: []string{"name", "protocol", "config"}, Properties: map[string]*huma.Schema{
		"name": {Type: "string"}, "protocol": {Type: "string"}, "description": {Type: "string", Nullable: true}, "engine": {Type: "string", Nullable: true}, "enabled": {Type: "boolean"}, "awgProtocol": {Type: "integer", Nullable: true}, "config": {Type: "object"}, "revisionSource": {Type: "string"},
	}}
	op.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
	huma.Register(api, op, func(ctx context.Context, _ *struct{}) (*profileCreateReply, error) {
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok {
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
		if len(raw) == 0 {
			var c httpjson.Check
			c.Issue(httpjson.BodyTypeIssue("object", []any{}, httpjson.AbsentBody{}))
			return nil, httpjson.Refused(400, c.Refusal())
		}
		in, err := profileinput.Parse(raw)
		if err != nil {
			var invalid *profileinput.ValidationError
			if !errors.As(err, &invalid) {
				return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
			}
			a := createAnswer(400, "VALIDATION_ERROR", "Invalid input")
			a.Body["issues"] = invalid.Issues
			return nil, a
		}
		p, ok := kernel.ActingPrincipal(ctx)
		if !ok {
			return nil, createAnswer(401, "UNAUTHORIZED", "Unauthorized")
		}
		meta := profilecreate.Metadata{Source: in.RevisionSource}
		if p.Token != nil {
			kind := "apiToken"
			meta.ActorType = &kind
			meta.ActorName = &p.Token.Name
		} else if p.AdminLabel != "" {
			kind := "admin"
			meta.ActorType = &kind
			meta.ActorName = &p.AdminLabel
		}
		row, err := w.Create(ctx, in, meta)
		if err != nil {
			var clash *profilecreate.NameTaken
			var pair *profilecreate.RangeError
			switch {
			case errors.As(err, &clash):
				return nil, createAnswer(409, "CONFLICT", clash.Error())
			case errors.As(err, &pair):
				var c httpjson.Check
				c.Issue(map[string]any{"code": "custom", "message": pair.Message, "path": []string{"config", pair.Field}})
				return nil, httpjson.Refused(400, c.Refusal())
			default:
				return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
			}
		}
		return &profileCreateReply{Body: row}, nil
	})
}
