package users

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// UpdateWriter commits an operator's edit, returning the saved public user DTO.
type UpdateWriter interface {
	UpdateUser(context.Context, uuid.UUID, UpdateUserInput) (User, error)
}

// RegisterUpdate registers the mutation; its authenticated group must install httpjson.ParseBody.
func RegisterUpdate(api huma.API, writer UpdateWriter) {
	huma.Register(api, huma.Operation{
		OperationID: "updateUser", Method: "PUT", Path: "/api/users/{id}",
		Summary: "Update a subscriber", Tags: []string{"users"},
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{
			"application/json": {Schema: updateSchema()},
		}},
	}, func(ctx context.Context, in *oneInput) (*userOutput, error) {
		id, pathErr := pathID(in.ID)
		if pathErr != nil {
			return nil, pathErr
		}
		payload, parsed := httpjson.ParsedBody(ctx)
		if !parsed {
			return nil, maskedUpdateError()
		}
		edit, err := parseUpdate(payload)
		if err != nil {
			return nil, err
		}
		user, err := writer.UpdateUser(ctx, id, edit)
		switch {
		case err == nil:
			return &userOutput{Body: user}, nil
		case errors.Is(err, ErrMembershipUserNotFound):
			return nil, httpjson.MissingID("User", in.ID)
		case errors.Is(err, ErrUserRoutingPresetNotFound):
			// Fastify quotes the submitted identifier with its original spelling.
			obj, _ := payload.(map[string]any)
			original, _ := obj["customRoutingPresetId"].(string)
			return nil, &httpjson.Answer{Status: 400, Body: map[string]any{"error": "ROUTING_PRESET_NOT_FOUND", "message": "Routing preset " + original + " does not exist", "field": "customRoutingPresetId"}}
		case errors.Is(err, ErrMembershipSquadNotFound):
			return nil, &httpjson.Answer{Status: 409, Body: map[string]any{"error": "REFERENCED", "message": "This record is still used by another one, remove that use first"}}
		default:
			return nil, maskedUpdateError()
		}
	})
}

func maskedUpdateError() *httpjson.Answer {
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}

func updateStrategies() []string { return []string{"no_reset", "day", "week", "month", "rolling"} }
func updateStatuses() []string   { return []string{"active", "disabled"} }
func updateProtocols() []string {
	return []string{"hysteria", "xray", "amneziawg", "naive", "shadowsocks", "mtproto", "mieru"}
}

var updateDateTime = regexp.MustCompile(`^(?:(?:\d\d[2468][048]|\d\d[13579][26]|\d\d0[48]|[02468][048]00|[13579][26]00)-02-29|\d{4}-(?:(?:0[13578]|1[02])-(?:0[1-9]|[12]\d|3[01])|(?:0[469]|11)-(?:0[1-9]|[12]\d|30)|(?:02)-(?:0[1-9]|1\d|2[0-8])))T(?:(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z))$`)
var updateEmail = regexp.MustCompile(`^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`)

const bothUpdatePresets = "routingPreset and customRoutingPresetId are both set: a user or a squad takes one preset, a built-in or an own one"

// updateSchema describes the fields without passing Huma-coerced values to the writer.
func updateSchema() *huma.Schema {
	enum := func(values []string) *huma.Schema {
		s := &huma.Schema{Type: "string"}
		for _, value := range values {
			s.Enum = append(s.Enum, value)
		}
		return s
	}
	preset := enum(builtInPresets())
	preset.Nullable = true
	preset.Enum = append(preset.Enum, nil)
	return &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{
		"status": enum(updateStatuses()), "trafficLimitStrategy": enum(updateStrategies()),
		"trafficLimitGb":  {Type: "integer", Nullable: true, Minimum: new(1.0), Maximum: new(float64(math.MaxInt64 / bytesPerGiB))},
		"hwidDeviceLimit": {Type: "integer", Nullable: true, Minimum: new(0.0), Maximum: new(float64(math.MaxInt32))},
		"expireAt":        {Type: "string", Format: "date-time", Pattern: updateDateTime.String(), Nullable: true},
		"description":     {Type: "string", MaxLength: new(1000), Nullable: true},
		"tag":             {Type: "string", MaxLength: new(64), Nullable: true},
		"telegramId":      {AnyOf: []*huma.Schema{{Type: "integer", Nullable: true}, {Type: "string", Pattern: `^\d+$`}}},
		"email":           {Type: "string", Format: "email", MaxLength: new(255), Nullable: true},
		"groupIds":        {Type: "array", Items: &huma.Schema{Type: "string", Format: "uuid"}},
		"routingPreset":   preset, "customRoutingPresetId": {Type: "string", Format: "uuid", Nullable: true},
		"enabledProtocols": {Type: "array", Items: enum(updateProtocols())},
	}}
}

func updateType(v any) string {
	switch v.(type) {
	case httpjson.AbsentBody:
		return "undefined"
	case nil:
		return "null"
	case json.Number:
		return "number"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "array"
	default:
		return "object"
	}
}

func typeIssue(path []any, expected string, v any) map[string]any {
	return map[string]any{"expected": expected, "code": "invalid_type", "path": path, "message": "Invalid input: expected " + expected + ", received " + updateType(v)}
}

type updateCheck struct {
	httpjson.Check
	values map[string]any
}

func (c *updateCheck) invalidType(field, expected string, value any) {
	c.Issue(typeIssue([]any{field}, expected, value))
}

func (c *updateCheck) stringField(field string, validate func(string)) Field[string] {
	v, ok := c.values[field]
	out := Field[string]{Set: ok}
	if !ok || v == nil {
		return out
	}
	s, ok := v.(string)
	if !ok {
		c.invalidType(field, "string", v)
		return out
	}
	if validate != nil {
		validate(s)
	}
	out.Value = &s
	return out
}

func (c *updateCheck) enumField(field string, values []string, nullable bool) Field[string] {
	v, set := c.values[field]
	out := Field[string]{Set: set}
	if !set || v == nil && nullable {
		return out
	}
	s, _ := v.(string)
	if c.Enum(field, s, values) {
		out.Value = &s
	}
	return out
}

func (c *updateCheck) integer(field string, rules httpjson.NumberRules) Field[int64] {
	v, set := c.values[field]
	out := Field[int64]{Set: set}
	if !set || v == nil {
		return out
	}
	n, ok := v.(json.Number)
	if !ok {
		c.invalidType(field, "number", v)
		return out
	}
	if parsed, ok := c.Number(field, n.String(), rules); ok {
		out.Value = new(int64(parsed))
	}
	return out
}

func (c *updateCheck) format(field, format string, re *regexp.Regexp, s, message string) {
	if re.MatchString(s) {
		return
	}
	c.Issue(map[string]any{"origin": "string", "code": "invalid_format", "format": format, "pattern": "/" + re.String() + "/", "path": []any{field}, "message": message})
}

func issuesOf(c *httpjson.Check) []any {
	if r := c.Refusal(); r != nil {
		return r.Fields["issues"].([]any)
	}
	return nil
}

func (c *updateCheck) telegram(in *UpdateUserInput) {
	const field = "telegramId"
	v, set := c.values[field]
	if !set || v == nil {
		in.TelegramID.Set = set
		return
	}
	if s, ok := v.(string); ok {
		if c.Regex(field, s, `^\d+$`, `Invalid string: must match pattern /^\d+$/`) {
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				in.OutOfRangeField = field
				return
			}
			in.TelegramID = Field[int64]{Set: true, Value: &n}
		}
		return
	}
	var numberBranch httpjson.Check
	if n, ok := v.(json.Number); ok {
		if value, ok := numberBranch.Number(field, n.String(), httpjson.NumberRules{Int: true}); ok {
			in.TelegramID = Field[int64]{Set: true, Value: new(int64(value))}
			return
		}
	} else {
		numberBranch.Issue(typeIssue([]any{}, "number", v))
	}
	issues := issuesOf(&numberBranch)
	// A range failure is continuable: Zod keeps this branch's issues directly.
	if issues[0].(map[string]any)["code"] != "invalid_type" {
		for _, issue := range issues {
			c.Issue(issue.(map[string]any))
		}
		return
	}
	for _, issue := range issues {
		issue.(map[string]any)["path"] = []any{}
	}
	c.Issue(map[string]any{"code": "invalid_union", "errors": [][]any{issues, {typeIssue([]any{}, "string", v)}}, "path": []any{field}, "message": "Invalid input"})
}

func updateArray[T any](c *updateCheck, field string, parse func(*httpjson.Check, string) (T, bool), enum bool) *[]T {
	v, set := c.values[field]
	if !set {
		return nil
	}
	rows, ok := v.([]any)
	if !ok {
		c.invalidType(field, "array", v)
		return nil
	}
	out := make([]T, 0, len(rows))
	for i, raw := range rows {
		var item httpjson.Check
		s, ok := raw.(string)
		if !ok && !enum {
			c.Issue(typeIssue([]any{field, i}, "string", raw))
			continue
		}
		if value, ok := parse(&item, s); ok {
			out = append(out, value)
			continue
		}
		for _, v := range issuesOf(&item) {
			issue := v.(map[string]any)
			issue["path"] = []any{field, i}
			c.Issue(issue)
		}
	}
	return &out
}

func (c *updateCheck) canRefine() bool {
	for _, v := range issuesOf(&c.Check) {
		switch v.(map[string]any)["code"] {
		case "invalid_type", "invalid_value", "invalid_union":
			return false
		}
	}
	return true
}

// parseUpdate follows UpdateUserSchema in declaration order, including its final
// refinement. Unknown keys are stripped and empty arrays are retained.
func parseUpdate(value any) (UpdateUserInput, error) {
	var in UpdateUserInput
	values, ok := value.(map[string]any)
	c := updateCheck{values: values}
	if !ok {
		c.Issue(typeIssue([]any{}, "object", value))
		return in, badRequest(&c.Check)
	}
	in.Status = c.enumField("status", updateStatuses(), false).Value
	in.TrafficLimitGb = c.integer("trafficLimitGb", httpjson.NumberRules{Int: true, Positive: true})
	in.TrafficLimitStrategy = c.enumField("trafficLimitStrategy", updateStrategies(), false).Value
	exp := c.stringField("expireAt", nil)
	in.ExpireAt.Set = exp.Set
	if exp.Value != nil {
		s := *exp.Value
		if updateDateTime.MatchString(s) {
			t, err := time.Parse(time.RFC3339Nano, s)
			if err == nil {
				in.ExpireAt.Value = new(t.UTC().Truncate(time.Millisecond))
			}
		} else {
			c.format("expireAt", "datetime", updateDateTime, s, "Invalid ISO datetime")
		}
	}
	parseUserOverrides(&c, &in)
	return in, badRequest(&c.Check)
}

func parseUserOverrides(c *updateCheck, in *UpdateUserInput) {
	hwid := c.integer("hwidDeviceLimit", httpjson.NumberRules{Int: true, NonNegative: true})
	in.HwidDeviceLimit.Set = hwid.Set
	if hwid.Value != nil {
		if *hwid.Value > math.MaxInt32 {
			in.OutOfRangeField = "hwidDeviceLimit"
		} else {
			in.HwidDeviceLimit.Value = new(int32(*hwid.Value))
		}
	}
	in.Description = c.stringField("description", func(s string) { c.Length("description", s, 0, 1000) })
	in.Tag = c.stringField("tag", func(s string) { c.Length("tag", s, 0, 64) })
	c.telegram(in)
	in.Email = c.stringField("email", func(s string) {
		c.format("email", "email", updateEmail, s, "Invalid email address")
		c.Length("email", s, 0, 255)
	})
	in.GroupIDs = updateArray(c, "groupIds", func(item *httpjson.Check, s string) (uuid.UUID, bool) {
		if !item.PermissiveUUID("groupIds", s) {
			return uuid.Nil, false
		}
		return uuid.MustParse(s), true
	}, false)
	in.RoutingPreset = c.enumField("routingPreset", builtInPresets(), true)
	own := c.stringField("customRoutingPresetId", nil)
	in.CustomRoutingPresetID.Set = own.Set
	if own.Value != nil {
		id, r := httpjson.ParseUUID("customRoutingPresetId", *own.Value)
		if r == nil {
			in.CustomRoutingPresetID.Value = &id
		} else {
			c.Issue(r.Fields["issues"].([]any)[0].(map[string]any))
		}
	}
	in.EnabledProtocols = updateArray(c, "enabledProtocols", func(item *httpjson.Check, s string) (string, bool) {
		return s, item.Enum("enabledProtocols", s, updateProtocols())
	}, true)
	if in.RoutingPreset.Value != nil && own.Value != nil && c.canRefine() {
		c.Issue(map[string]any{"code": "custom", "path": []any{"customRoutingPresetId"}, "message": bothUpdatePresets})
	}
}
