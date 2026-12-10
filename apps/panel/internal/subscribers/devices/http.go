package devices

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/danielgtaylor/huma/v2"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type userInput struct {
	UserID string `path:"userId"`
}
type deviceInput struct {
	ID string `path:"id"`
}
type inventoryInput struct{ values url.Values }
type inventoryOutput struct{ Body inventory }
type userOutput struct {
	Body struct {
		Devices []device `json:"devices"`
	}
}

func (in *inventoryInput) Resolve(ctx huma.Context) []error {
	ctx.SetHeader("Cache-Control", "no-store")
	in.values = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}

// Fastify applies the session guard before the inventory query schema.
// inventoryAPI must require an admin session even for full API tokens.
func Register(api, inventoryAPI huma.API, store *Store) {
	huma.Register(api, huma.Operation{
		OperationID: "userHWIDDevices", Method: http.MethodGet, Path: "/api/users/{userId}/hwid-devices", Tags: []string{"users"},
	}, func(ctx context.Context, in *userInput) (*userOutput, error) {
		id, rf := httpjson.ParseUUID("userId", in.UserID)
		if rf != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, rf)
		}
		rows, err := store.userDevices(ctx, id)
		if err != nil {
			return nil, err
		}
		out := &userOutput{}
		out.Body.Devices = rows
		return out, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "deleteHWIDDevice", Method: http.MethodDelete, Path: "/api/hwid-devices/{id}", Tags: []string{"hwid-devices"}, DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, in *deviceInput) (*struct{}, error) {
		id, rf := httpjson.ParseUUID("id", in.ID)
		if rf != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, rf)
		}
		if err := store.remove(ctx, id); err != nil {
			return nil, err
		}
		return nil, nil
	})
	huma.Register(inventoryAPI, huma.Operation{
		OperationID: "listHWIDDevices", Method: http.MethodGet, Path: "/api/hwid-devices", Tags: []string{"hwid-devices"},
	}, func(ctx context.Context, in *inventoryInput) (*inventoryOutput, error) {
		f, rf := parseFilter(in.values)
		if rf != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, rf)
		}
		data, err := store.inventory(ctx, f)
		if err != nil {
			return nil, err
		}
		return &inventoryOutput{Body: data}, nil
	})
}

func parseFilter(q url.Values) (filter, *kernel.Refusal) {
	f := filter{limit: 50}
	var c httpjson.Check
	if v := q["search"]; len(v) > 1 {
		c.Issue(map[string]any{"expected": "string", "code": "invalid_type", "path": []string{"search"}, "message": "Invalid input: expected string, received array"})
	} else if len(v) == 1 {
		// ECMAScript trim includes the BOM and excludes NEXT LINE.
		f.search = strings.TrimFunc(v[0], func(r rune) bool {
			return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\uFEFF\u2028\u2029", r)
		})
		c.Length("search", f.search, 0, 160)
	}
	bounded := func(key string, minValue, maxValue float64, fallback int32) int32 {
		if !q.Has(key) {
			return fallback
		}
		n, ok := c.Number(key, strings.Join(q[key], ","), httpjson.NumberRules{Int: true, Min: &minValue, Max: &maxValue})
		if !ok {
			return fallback
		}
		return int32(n)
	}
	f.offset = bounded("offset", 0, 1000000, 0)
	f.limit = bounded("limit", 1, 100, 50)
	if q.Has("atLimit") {
		value := strings.Join(q["atLimit"], ",")
		if c.Enum("atLimit", value, []string{"true", "false"}) {
			f.atLimit = value == "true"
		}
	}
	return f, c.Refusal()
}
