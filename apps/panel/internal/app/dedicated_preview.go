package app

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func dedicatedPreviewError(description string, code ...any) *huma.Response {
	return &huma.Response{
		Description: description,
		Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{
			Type: "object", Required: []string{"error"},
			Properties: map[string]*huma.Schema{
				"error":   {Type: "string", Enum: code},
				"message": {Type: "string"},
			},
		}}},
	}
}

func dedicatedRateLimitError() *huma.Response {
	limited := dedicatedPreviewError("Rate limit exceeded", "RATE_LIMITED")
	limited.Content["application/json"].Schema.Properties["retryAfterSeconds"] = &huma.Schema{Type: "integer"}
	limited.Headers = map[string]*huma.Header{"Retry-After": {Description: "Seconds to wait before retrying", Schema: &huma.Schema{Type: "integer"}}}
	return limited
}

func registerDedicatedPreview(admin huma.API, pool *pgxpool.Pool, clock kernel.Clock) {
	type input struct {
		ID string `path:"id"`
	}
	type reply struct{ Body exitrights.DedicatedPreview }
	huma.Register(admin, huma.Operation{
		OperationID: "getDedicatedNodePreview", Method: http.MethodGet,
		Path: "/api/product-access/dedicated-nodes/{id}/preview", Tags: []string{"product-access"},
		Summary:     "Inspect current address and route conflicts without reserving a node",
		Description: "Requires an administrator cookie session. Counts describe one snapshot and cannot authorize a reservation. Without a ready inventory, only resources on this node can be matched.",
		Security:    []map[string][]string{{"OperatorCookie": {}}},
		Responses: map[string]*huma.Response{
			"400": dedicatedPreviewError("Invalid node identifier", "INVALID_PRODUCT_ACCESS"),
			"401": dedicatedPreviewError("Missing or invalid credentials"),
			"403": dedicatedPreviewError("Administrator cookie session required"),
			"404": dedicatedPreviewError("Unknown or deleted node", "NOT_FOUND"),
			"429": dedicatedRateLimitError(),
			"500": dedicatedPreviewError("Cannot read the inventory or resource claims", "INTERNAL_ERROR"),
			"503": dedicatedPreviewError("Session check unavailable"),
		},
	}, func(ctx context.Context, in *input) (*reply, error) {
		node, ok := productAccessID(in.ID)
		if !ok || node.String() != in.ID {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var out reply
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			view, found, err := exitrights.ReadDedicatedPreview(ctx, tx, node, clock.Now())
			if err != nil {
				return fmt.Errorf("load dedicated preview: %w", err)
			}
			if !found {
				return productaccess.ErrNotFound
			}
			out.Body = view
			return nil
		})
		if err != nil {
			return nil, productAccessError(err)
		}
		return &out, nil
	})
}
