package dashboard

import (
	"context"
	"encoding/json"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const OverviewPath = "/api/dashboard/overview"
const TrafficSeriesPath = "/api/dashboard/traffic-series"

// ValidatePeriodQuery matches Fastify's schema stage between authentication and scope checks.
func ValidatePeriodQuery(path, rawQuery string) *httpjson.Answer {
	if path != TrafficSeriesPath && path != StatsPath {
		return nil
	}
	return validatePeriods(path, httpjson.ParseQuery(rawQuery)["period"])
}

func validatePeriods(path string, values []string) *httpjson.Answer {
	var message string
	switch len(values) {
	case 0:
		if path == TrafficSeriesPath {
			message = "querystring must have required property 'period'"
		}
	case 1:
		period := values[0]
		n, _ := seriesWindow(period)
		valid := n != 0
		if path == StatsPath {
			valid = period == "1h" || period == "24h" || period == "7d"
		}
		if !valid {
			message = "querystring/period must be equal to one of the allowed values"
		}
	default:
		message = "querystring/period must be string"
	}
	if message == "" {
		return nil
	}
	return &httpjson.Answer{Status: 400, Body: map[string]any{"error": "REQUEST_REJECTED", "message": message}}
}

type overviewOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         map[string]json.RawMessage
}

func RegisterOverview(api huma.API, overview *Overview) {
	huma.Register(api, huma.Operation{OperationID: "getDashboardOverview", Method: "GET", Path: OverviewPath, Tags: []string{"dashboard"}}, func(ctx context.Context, _ *struct{}) (*overviewOutput, error) {
		data, err := overview.read(ctx)
		if err != nil {
			return nil, err
		}
		if kernel.MonitoringOverview(ctx) {
			public := make(map[string]json.RawMessage, 5)
			for _, k := range []string{"users", "traffic", "system", "inventory", "byProtocol"} {
				if value, ok := data[k]; ok {
					public[k] = value
				}
			}
			return &overviewOutput{CacheControl: "no-store", Body: public}, nil
		}
		return &overviewOutput{Body: data}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "getDashboardTrafficSeries", Method: "GET", Path: TrafficSeriesPath, Tags: []string{"dashboard"}, Parameters: []*huma.Param{httpjson.StringParam("period", true)}}, func(ctx context.Context, in *periodInput) (*struct{ Body trafficSeries }, error) {
		if refusal := validatePeriods(TrafficSeriesPath, in.values); refusal != nil {
			return nil, refusal
		}
		result, err := overview.series(ctx, in.values[0])
		if err != nil {
			return nil, err
		}
		return &struct{ Body trafficSeries }{result}, nil
	})
}
