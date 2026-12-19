package templates

import (
	"context"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"log/slog"
	"time"
)

type previewOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         samplePreview
}
type dryRunOutput struct{ Body sampleResult }

func RegisterSamples(regular huma.API, s *Store) {
	huma.Register(regular, op("previewSubscriptionTemplate", "GET", "/{id}/preview", 200, nil, nil), func(ctx context.Context, in *idPath) (*previewOutput, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		out, e := s.preview(ctx, id)
		if e != nil {
			return nil, writeFailure(e)
		}
		return &previewOutput{CacheControl: "no-store", Body: out}, nil
	})
	huma.Register(regular, op("dryRunSubscriptionTemplate", "POST", "/dry-run", 200, []string{"type", "body"}, requestProperties("type", "body")), func(ctx context.Context, _ *struct{}) (*dryRunOutput, error) {
		f, bad := fields(ctx, false)
		if bad != nil {
			return nil, bad
		}
		t := f.kind(true)
		b := f.text("body", true)
		if r := f.result(); r != nil {
			return nil, r
		}
		out, e := checkSample(ctx, *t, *b)
		if e != nil {
			return nil, writeFailure(e)
		}
		if e = s.badge(ctx, *t, *b, out.Check.OK, time.Now()); e != nil {
			slog.WarnContext(ctx, "Could not persist subscription template check")
		}
		return &dryRunOutput{out}, nil
	})
}
