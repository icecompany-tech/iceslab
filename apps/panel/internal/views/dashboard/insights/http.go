package insights

import (
	"context"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	"net/url"
	"strings"
)

type input struct{ query url.Values }

func (in *input) Resolve(ctx huma.Context) []error {
	in.query = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}

type listOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         requestList
}

func Register(api, session huma.API, read *Reader) {
	huma.Register(api, huma.Operation{OperationID: "dashboardInsights", Method: "GET", Path: "/api/dashboard/insights", Tags: []string{"dashboard"}}, func(ctx context.Context, in *input) (*struct{ Body summary }, error) {
		s, err := read.summary(ctx, windowDays(in.query["days"]))
		if err != nil {
			return nil, err
		}
		return &struct{ Body summary }{s}, nil
	})
	huma.Register(session, huma.Operation{OperationID: "dashboardSubscriptionRequests", Method: "GET", Path: "/api/dashboard/subscription-requests", Tags: []string{"dashboard"}}, func(ctx context.Context, in *input) (*listOutput, error) {
		f, rf := parse(in.query)
		if rf != nil {
			return nil, httpjson.Refused(400, rf)
		}
		list, err := read.requests(ctx, f)
		if err != nil {
			return nil, err
		}
		if list == nil {
			return nil, &httpjson.Answer{Status: 404, Body: map[string]any{"error": "HOST_NOT_FOUND"}}
		}
		return &listOutput{CacheControl: "no-store", Body: *list}, nil
	})
}
func parse(q url.Values) (filter, *kernel.Refusal) {
	var c httpjson.Check
	text := func(key string, maxLen int, trim bool) string {
		v := q[key]
		if len(v) > 1 {
			c.Issue(map[string]any{"expected": "string", "code": "invalid_type", "path": []string{key}, "message": "Invalid input: expected string, received array"})
			return ""
		}
		if len(v) == 0 {
			return ""
		}
		val := v[0]
		if trim {
			val = names.Trim(val)
		}
		c.Length(key, val, 0, maxLen)
		return val
	}
	num := func(key string, low, high float64, def int) int {
		if !q.Has(key) {
			return def
		}
		x, ok := c.Number(key, strings.Join(q[key], ","), httpjson.NumberRules{Int: true, Min: &low, Max: &high})
		if !ok {
			return def
		}
		return int(x)
	}
	f := filter{}
	f.search = text("search", 160, true)
	f.skip = num("offset", 0, 1000000, 0)
	f.take = num("limit", 1, 100, 50)
	f.days = num("days", 1, 90, 7)
	f.client = text("client", 64, false)
	if v := q["hostId"]; len(v) > 1 {
		c.Issue(map[string]any{"expected": "string", "code": "invalid_type", "path": []string{"hostId"}, "message": "Invalid input: expected string, received array"})
	} else if len(v) == 1 {
		id, rf := httpjson.ParseUUID("hostId", v[0])
		if rf != nil {
			for _, issue := range rf.Fields["issues"].([]any) {
				c.Issue(issue.(map[string]any))
			}
		} else {
			f.host = &id
		}
	}
	return f, c.Refusal()
}
