package preview

import (
	"context"
	"net/http"
	"net/url"

	"github.com/danielgtaylor/huma/v2"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const issuePath = "/api/settings/subscription/preview-url"
const renderPrefix = "/api/settings/subscription/preview/"

type previewQuery struct{ values url.Values }

func (q *previewQuery) Resolve(ctx huma.Context) []error {
	q.values = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}

type renderInput struct {
	previewQuery
	Token string `path:"token"`
}

type issueOutput struct{ Body ticketReply }

type previewHTML struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

func noStore(ctx huma.Context, next func(huma.Context)) {
	ctx.SetHeader("Cache-Control", "no-store")
	next(ctx)
}

func publicHeaders(ctx huma.Context, next func(huma.Context)) {
	ctx.SetHeader("Referrer-Policy", "no-referrer")
	noStore(ctx, next)
}

// Register installs the issuer on the app's auth, scopes and body-parsing
// group, and the ticket-only renderer on its public group.
func Register(protected, public huma.API, service *Service) {
	issue := func(ctx context.Context, input any) (*issueOutput, error) {
		data, bad := parseTicket(input)
		if bad != nil {
			return nil, bad
		}
		body, err := service.issue(ctx, data)
		if err != nil {
			return nil, err
		}
		return &issueOutput{Body: body}, nil
	}
	huma.Register(protected, huma.Operation{
		OperationID: "issueSubscriptionPreviewURL", Method: http.MethodGet, Path: issuePath,
		Summary: "Issue a preview URL for the saved subscription page settings", Tags: []string{"settings"},
		Parameters:  []*huma.Param{httpjson.StringParam("state", false), httpjson.StringParam("lang", false)},
		Middlewares: huma.Middlewares{noStore},
	}, func(ctx context.Context, input *previewQuery) (*issueOutput, error) {
		fields := make(map[string]any, 2)
		queryValue(input.values, "state", fields)
		queryValue(input.values, "lang", fields)
		return issue(ctx, fields)
	})
	op := huma.Operation{
		OperationID: "issueSubscriptionDraftPreviewURL", Method: http.MethodPost, Path: issuePath,
		Summary: "Issue a preview URL for draft subscription page settings", Tags: []string{"settings"},
		Middlewares: huma.Middlewares{noStore},
	}
	huma.Register(protected, op, func(ctx context.Context, _ *struct{}) (*issueOutput, error) {
		body, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, errInternal()
		}
		return issue(ctx, body)
	})
	path := protected.OpenAPI().Paths[op.Path]
	path.Post = documentPreviewWrite(path.Post, previewRequestBody())
	huma.Register(public, huma.Operation{
		OperationID: "renderSubscriptionPreview", Method: http.MethodGet, Path: renderPrefix + "{token}",
		Summary: "Render an expiring ticket for a synthetic subscription page", Tags: []string{"settings"},
		Parameters:  []*huma.Param{httpjson.StringParam("lang", false)},
		Middlewares: huma.Middlewares{publicHeaders},
	}, func(ctx context.Context, input *renderInput) (*previewHTML, error) {
		if _, bad := httpjson.ParseUUID("token", input.Token); bad != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, bad)
		}
		fields := make(map[string]any, 1)
		queryValue(input.values, "lang", fields)
		data, bad := parseTicket(fields)
		if bad != nil {
			return nil, bad
		}
		html, err := service.render(ctx, input.Token, data.Lang)
		if err != nil {
			return nil, err
		}
		return &previewHTML{ContentType: "text/html; charset=utf-8", Body: []byte(html)}, nil
	})
}

func documentPreviewWrite(op *huma.Operation, body *huma.RequestBody) *huma.Operation {
	documented := *op
	documented.RequestBody = body
	return &documented
}

func previewRequestBody() *huma.RequestBody {
	pageApps := make([]any, 0, len(snapshot.PageAppIDs()))
	for _, id := range snapshot.PageAppIDs() {
		pageApps = append(pageApps, id)
	}
	localized := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{
		"ru": {Type: "string", MaxLength: new(400)}, "en": {Type: "string", MaxLength: new(400)},
	}}
	deadTexts := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{
		"expired": localized, "limited": localized, "disabled": localized,
	}}
	draft := &huma.Schema{Type: "object", AdditionalProperties: false, Properties: map[string]*huma.Schema{
		keyTitle:  {Type: "string", MinLength: new(1), MaxLength: new(128), Nullable: true},
		keyLocale: {Type: "string", Enum: []any{"ru", "en", nil}, Nullable: true},
		keyApps:   {Type: "array", MaxItems: new(len(pageApps)), Items: &huma.Schema{Type: "string", Enum: pageApps}, Nullable: true},
		keyDead:   {AnyOf: []*huma.Schema{deadTexts, {Type: "null"}}},
	}}
	schema := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{
		"state": {Type: "string", Enum: []any{"active", "expiring", "expired", "limited", "disabled"}},
		"lang":  {Type: "string", Enum: []any{"ru", "en"}},
		"draft": draft,
	}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
