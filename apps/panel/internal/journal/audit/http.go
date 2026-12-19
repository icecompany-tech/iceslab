package audit

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type filter struct {
	action, search, outcome, targetKind, rawTargetID, cursor string
	targetID, actorID                                        *uuid.UUID
	from, to                                                 *time.Time
	limit                                                    int32
}
type input struct{ q url.Values }

func (in *input) Resolve(ctx huma.Context) []error {
	in.q = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}

type output struct{ Body page }

// sessionAPI refuses API tokens in onRequest, before query validation.
func Register(sessionAPI huma.API, store *Store) {
	huma.Register(sessionAPI, huma.Operation{OperationID: "listAdminAudit", Method: http.MethodGet, Path: "/api/audit", Tags: []string{"audit"}}, func(ctx context.Context, in *input) (*output, error) {
		f, refusal := parseFilter(in.q)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		page, err := store.list(ctx, f)
		if errors.Is(err, errCursor) {
			return nil, &httpjson.Answer{Status: http.StatusBadRequest, Body: map[string]any{"error": "BAD_CURSOR", "message": "The cursor is not one this list handed out"}}
		}
		if err != nil {
			return nil, err
		}
		return &output{Body: page}, nil
	})
}

const actionPattern = `^[a-zA-Z]+(\.[a-zA-Z]+)*\.?$`

// Zod returns the complete pattern in a datetime validation issue.
const datePattern = `(?:(?:\d\d[2468][048]|\d\d[13579][26]|\d\d0[48]|[02468][048]00|[13579][26]00)-02-29|\d{4}-(?:(?:0[13578]|1[02])-(?:0[1-9]|[12]\d|3[01])|(?:0[469]|11)-(?:0[1-9]|[12]\d|30)|(?:02)-(?:0[1-9]|1\d|2[0-8])))`

var dateTimePattern = regexp.MustCompile("^" + datePattern + `T(?:(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|([+-](?:[01]\d|2[0-3]):[0-5]\d)))$`)

func parseFilter(q url.Values) (filter, *kernel.Refusal) {
	var c httpjson.Check
	f := filter{limit: 50}
	field := func(name string) (string, bool) {
		vs := q[name]
		if len(vs) > 1 {
			c.Issue(map[string]any{"expected": "string", "code": "invalid_type", "path": []string{name}, "message": "Invalid input: expected string, received array"})
		}
		return q.Get(name), len(vs) == 1
	}
	if value, ok := field("action"); ok {
		c.Length("action", value, 0, 64)
		c.Regex("action", value, actionPattern, "Invalid string: must match pattern /"+actionPattern+"/")
		f.action = value
	}
	if value, ok := field("search"); ok {
		f.search = strings.TrimFunc(value, func(r rune) bool {
			return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\uFEFF\u2028\u2029", r)
		})
		c.Length("search", f.search, 0, 160)
	}
	for _, e := range []struct {
		name   string
		to     *string
		values []string
	}{{"outcome", &f.outcome, []string{"ok", "refused", "failed"}}, {"targetKind", &f.targetKind, []string{"user", "node", "cascade", "node_policy", "admin", "api_token", "settings"}}} {
		if q.Has(e.name) {
			v := strings.Join(q[e.name], ",")
			if c.Enum(e.name, v, e.values) {
				*e.to = v
			}
		}
	}
	readID := func(name string) *uuid.UUID {
		v, ok := field(name)
		if !ok {
			return nil
		}
		id, r := httpjson.ParseUUID(name, v)
		if r != nil {
			for _, issue := range r.Fields["issues"].([]any) {
				c.Issue(issue.(map[string]any))
			}
			return nil
		}
		return &id
	}
	f.rawTargetID = q.Get("targetId")
	f.targetID = readID("targetId")
	f.actorID = readID("actorId")
	date := func(name string) *time.Time {
		v, ok := field(name)
		if !ok {
			return nil
		}
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil || !dateTimePattern.MatchString(v) {
			c.Issue(map[string]any{"origin": "string", "code": "invalid_format", "format": "datetime", "pattern": "/" + dateTimePattern.String() + "/", "path": []string{name}, "message": "Invalid ISO datetime"})
			return nil
		}
		t = t.Truncate(time.Millisecond)
		return &t
	}
	f.from = date("from")
	f.to = date("to")
	if q.Has("limit") {
		minValue, maxValue := 1.0, 200.0
		if n, ok := c.Number("limit", strings.Join(q["limit"], ","), httpjson.NumberRules{Int: true, Min: &minValue, Max: &maxValue}); ok {
			f.limit = int32(n)
		}
	}
	if v, ok := field("cursor"); ok {
		f.cursor = v
		c.Length("cursor", v, 1, 256)
	}
	return f, c.Refusal()
}
