package dashboard

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const StatsPath = "/api/dashboard/http-stats"

type periodInput struct{ values []string }

func (in *periodInput) Resolve(ctx huma.Context) []error {
	in.values = httpjson.ParseQuery(ctx.URL().RawQuery)["period"]
	return nil
}

type statsOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         Report
}

func RegisterStats(api huma.API, windows *Windows, clock kernel.Clock) {
	huma.Register(api, huma.Operation{OperationID: "getDashboardHTTPStats", Method: http.MethodGet, Path: StatsPath, Summary: "HTTP request counts and latencies by route", Tags: []string{"dashboard"}, Parameters: []*huma.Param{httpjson.StringParam("period", false)}}, func(_ context.Context, in *periodInput) (*statsOutput, error) {
		period := "24h"
		if len(in.values) > 0 {
			period = in.values[0]
		}
		if refusal := validatePeriods(StatsPath, in.values); refusal != nil {
			return nil, refusal
		}
		return &statsOutput{CacheControl: "no-store", Body: windows.Read(period, clock.Now())}, nil
	})
}
