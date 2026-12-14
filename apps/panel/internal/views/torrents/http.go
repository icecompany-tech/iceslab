package torrents

import (
	"context"
	"errors"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	"net/url"
	"strings"
)

type queryInput struct{ q url.Values }

func (in *queryInput) Resolve(ctx huma.Context) []error {
	in.q = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}
func validationAnswer(err error) *httpjson.Answer {
	var rf *kernel.Refusal
	if errors.As(err, &rf) {
		return httpjson.Refused(400, rf)
	}
	return nil
}
func parseFilter(q url.Values) (attemptsFilter, *kernel.Refusal) {
	var c httpjson.Check
	p := "7d"
	if q.Has("period") {
		p = strings.Join(q["period"], ",")
	}
	c.Enum("period", p, []string{"24h", "7d", "30d"})
	f := attemptsFilter{days: map[string]int{"24h": 1, "7d": 7, "30d": 30}[p]}
	if vs := q["search"]; len(vs) > 1 {
		c.Issue(httpjson.BodyTypeIssue("string", []any{"search"}, []any{}))
	} else if len(vs) == 1 {
		f.search = names.Trim(vs[0])
		c.Length("search", f.search, 0, 128)
	}
	if q.Has("disabled") {
		d := strings.Join(q["disabled"], ",")
		c.Enum("disabled", d, []string{"true", "false"})
		f.disabled = d == "true"
	}
	num := func(key string, lo, hi float64, def int) int {
		if !q.Has(key) {
			return def
		}
		n, ok := c.Number(key, strings.Join(q[key], ","), httpjson.NumberRules{Int: true, Min: &lo, Max: &hi})
		if !ok {
			return def
		}
		return int(n)
	}
	f.limit = num("limit", 1, 200, 50)
	f.offset = num("offset", 0, 1000000, 0)
	return f, c.Refusal()
}
func Register(read, write huma.API, s *Service) {
	huma.Register(read, huma.Operation{OperationID: "getTorrentSettings", Method: "GET", Path: "/api/torrents/settings", Tags: []string{"observations"}}, func(ctx context.Context, _ *struct{}) (*struct{ Body settingsResponse }, error) {
		p, _, err := getPolicy(ctx, s.db)
		if err != nil {
			if validation := validationAnswer(err); validation != nil {
				return nil, validation
			}
			return nil, err
		}
		return &struct{ Body settingsResponse }{response(p)}, nil
	})
	op := huma.Operation{OperationID: "updateTorrentSettings", Method: "PUT", Path: "/api/torrents/settings", Tags: []string{"observations"}}
	huma.Register(write, op, func(ctx context.Context, _ *struct{}) (*struct{ Body settingsResponse }, error) {
		raw, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, errors.New("missing content parser")
		}
		p, confirm, rf := parsePolicy(raw, true, func() []string { return httpjson.ParsedObjectKeys(ctx) })
		if rf != nil {
			return nil, httpjson.Refused(400, rf)
		}
		blocked, err := s.save(ctx, p, confirm)
		if err != nil {
			if validation := validationAnswer(err); validation != nil {
				return nil, validation
			}
			return nil, err
		}
		if blocked {
			return nil, &httpjson.Answer{Status: 409, Body: map[string]any{"error": "TORRENT_CONFIRM_REQUIRED"}}
		}
		return &struct{ Body settingsResponse }{response(p)}, nil
	})
	path := write.OpenAPI().Paths[op.Path]
	path.Put = documentTorrentWrite(path.Put, torrentRequestBody())
	huma.Register(read, huma.Operation{OperationID: "getTorrentAttempts", Method: "GET", Path: "/api/torrents/attempts", Tags: []string{"observations"}}, func(ctx context.Context, in *queryInput) (*struct{ Body attempts }, error) {
		f, rf := parseFilter(in.q)
		if rf != nil {
			return nil, httpjson.Refused(400, rf)
		}
		out, err := s.attempts(ctx, f)
		if err != nil {
			if validation := validationAnswer(err); validation != nil {
				return nil, validation
			}
			return nil, err
		}
		return &struct{ Body attempts }{out}, nil
	})
}

func documentTorrentWrite(op *huma.Operation, body *huma.RequestBody) *huma.Operation {
	documented := *op
	documented.RequestBody = body
	return &documented
}

func torrentRequestBody() *huma.RequestBody {
	schema := &huma.Schema{Type: "object", AdditionalProperties: false,
		Required: []string{"recording", "retentionDays", "threshold", "windowHours", "action"},
		Properties: map[string]*huma.Schema{
			"recording":          {Type: "boolean"},
			"retentionDays":      {Type: "integer", Minimum: new(1.0), Maximum: new(365.0)},
			"threshold":          {Type: "integer", Minimum: new(1.0), Maximum: new(100000.0)},
			"windowHours":        {Type: "integer", Enum: []any{1, 24}},
			"action":             {Type: "string", Enum: []any{"record", "notify", "disable"}},
			"confirmAutoDisable": {Type: "boolean"},
		},
	}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
