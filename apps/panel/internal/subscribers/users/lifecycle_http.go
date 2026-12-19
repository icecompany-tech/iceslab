package users

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type LifecycleWriter interface {
	CreateUser(context.Context, CreateUserInput) (User, error)
	DeleteUser(context.Context, uuid.UUID) error
	ReissueCredentials(context.Context, uuid.UUID) (User, error)
	BulkUsers(context.Context, BulkInput) (BulkResult, error)
}

// RegisterLifecycle serves creation, soft deletion, credential replacement and
// bulk operations on an authenticated, body-parsed operator API.
func RegisterLifecycle(api huma.API, writer LifecycleWriter) {
	const path = "/api/users"
	tags := []string{"users"}
	schema := updateSchema()
	delete(schema.Properties, "status")
	schema.Properties["username"] = &huma.Schema{Type: "string", MinLength: new(3), MaxLength: new(64), Pattern: "^[a-zA-Z0-9_-]+$"}
	schema.Properties["subscriptionToken"] = &huma.Schema{Type: "string", MinLength: new(8), MaxLength: new(64), Pattern: "^[A-Za-z0-9_-]+$"}
	schema.Properties["expireDays"] = &huma.Schema{Type: "integer", Minimum: new(1.0), Nullable: true}
	schema.Properties["vlessUuid"] = &huma.Schema{Type: "string", Format: "uuid"}
	schema.Properties["createdAt"] = &huma.Schema{Type: "string", Format: "date-time", Pattern: updateDateTime.String()}
	schema.Properties["sourceId"] = &huma.Schema{Type: "string", MaxLength: new(128)}
	schema.Required = []string{"username"}
	body := func(s *huma.Schema) *huma.RequestBody {
		return &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: s}}}
	}
	huma.Register(api, huma.Operation{OperationID: "createUser", Method: "POST", Path: path, Tags: tags, Summary: "Create a subscriber", DefaultStatus: 201, RequestBody: body(schema)}, func(ctx context.Context, _ *struct{}) (*userOutput, error) {
		raw, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, maskedUpdateError()
		}
		in, err := parseCreateUser(raw)
		if err != nil {
			return nil, err
		}
		user, err := writer.CreateUser(ctx, in)
		if err != nil {
			return nil, createRefusal(err, in, raw)
		}
		return &userOutput{Body: user}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "deleteUser", Method: "DELETE", Path: path + "/{id}", Tags: tags, Summary: "Delete a subscriber", DefaultStatus: 204}, func(ctx context.Context, in *oneInput) (*struct{}, error) {
		id, refusal := pathID(in.ID)
		if refusal != nil {
			return nil, refusal
		}
		if err := writer.DeleteUser(ctx, id); err != nil {
			return nil, lifecycleFailure(err, in.ID)
		}
		return nil, nil
	})
	huma.Register(api, huma.Operation{OperationID: "reissueUserCredentials", Method: "POST", Path: path + "/{id}/reissue-credentials", Tags: tags, Summary: "Reissue subscriber credentials"}, func(ctx context.Context, in *oneInput) (*userOutput, error) {
		id, refusal := pathID(in.ID)
		if refusal != nil {
			return nil, refusal
		}
		u, err := writer.ReissueCredentials(ctx, id)
		if err != nil {
			return nil, lifecycleFailure(err, in.ID)
		}
		return &userOutput{Body: u}, nil
	})
	bulkSchema := &huma.Schema{Type: "object", Required: []string{"userIds", "action"}, Properties: map[string]*huma.Schema{
		"userIds":    {Type: "array", MinItems: new(1), MaxItems: new(500), Items: &huma.Schema{Type: "string", Format: "uuid"}},
		"action":     {Type: "string", Enum: []any{"extend", "reset-traffic", "revoke", "delete", "enable", "disable"}},
		"expireDays": {Type: "integer", Minimum: new(1.0)},
	}}
	type bulkOutput struct{ Body BulkResult }
	huma.Register(api, huma.Operation{OperationID: "bulkUsers", Method: "POST", Path: path + "/bulk", Tags: tags, Summary: "Apply a list of subscriber changes", RequestBody: body(bulkSchema)}, func(ctx context.Context, _ *struct{}) (*bulkOutput, error) {
		value, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, maskedUpdateError()
		}
		in, err := parseBulkUser(value)
		if err != nil {
			return nil, err
		}
		result, err := writer.BulkUsers(ctx, in)
		if err != nil {
			return nil, maskedUpdateError()
		}
		return &bulkOutput{Body: result}, nil
	})
}

func lifecycleFailure(err error, rawID string) *httpjson.Answer {
	if errors.Is(err, ErrMembershipUserNotFound) {
		return httpjson.MissingID("User", rawID)
	}
	return maskedUpdateError()
}

func createRefusal(err error, in CreateUserInput, raw any) error {
	status := 409
	var code, message, field string
	switch {
	case errors.Is(err, errUsernameTaken):
		code = "USERNAME_TAKEN"
		field = "username"
		message = fmt.Sprintf(`User "%s" already exists`, in.Username)
	case errors.Is(err, errImportedTokenTaken):
		code = "SUBSCRIPTION_TOKEN_TAKEN"
		field = "subscriptionToken"
		message = "Subscription token already in use"
	case errors.Is(err, errShortIDTaken):
		code = "SHORT_ID_TAKEN"
		message = "the generated short id is already in use; send the request again"
	case errors.Is(err, errSourceIDTaken), errors.Is(err, errSourceErased):
		field = "sourceId"
		source := ""
		if in.SourceID != nil {
			source = *in.SourceID
		}
		quoted, _ := json.Marshal(source)
		if errors.Is(err, errSourceErased) {
			code = "SOURCE_ID_ERASED"
			message = "the user imported from source id " + string(quoted) + " was deleted and erased; an import does not bring them back"
		} else {
			code = "SOURCE_ID_TAKEN"
			message = "a user imported from source id " + string(quoted) + " already exists"
		}
	case errors.Is(err, ErrMembershipDuplicate):
		code = "UNIQUE_CONFLICT"
		message = "the user collides with another on a unique constraint (group_members_pkey)"
	case errors.Is(err, errUnknownUnique):
		code = "UNIQUE_CONFLICT"
		message = "the user collides with another on a unique constraint (unnamed)"
	case errors.Is(err, ErrUserRoutingPresetNotFound):
		status = 400
		code = "ROUTING_PRESET_NOT_FOUND"
		field = "customRoutingPresetId"
		obj, _ := raw.(map[string]any)
		id, _ := obj[field].(string)
		message = "Routing preset " + id + " does not exist"
	case errors.Is(err, ErrMembershipSquadNotFound):
		code = "REFERENCED"
		message = "This record is still used by another one, remove that use first"
	default:
		return maskedUpdateError()
	}
	fields := map[string]any{"error": code, "message": message}
	if field != "" {
		fields["field"] = field
	}
	return &httpjson.Answer{Status: status, Body: fields}
}

func parseCreateUser(raw any) (CreateUserInput, error) {
	var in CreateUserInput
	values, ok := raw.(map[string]any)
	c := updateCheck{values: values}
	if !ok {
		c.Issue(typeIssue([]any{}, "object", raw))
		return in, badRequest(&c.Check)
	}
	text := func(field string, required bool) *string {
		value, set := values[field]
		if !set {
			if !required {
				return nil
			}
			value = httpjson.AbsentBody{}
		}
		s, ok := value.(string)
		if !ok {
			c.invalidType(field, "string", value)
			return nil
		}
		return &s
	}
	if name := text("username", true); name != nil {
		n := utf8.RuneCountInString(*name)
		if n < 3 {
			c.Issue(map[string]any{"origin": "string", "code": "too_small", "minimum": 3, "inclusive": true, "path": []string{"username"}, "message": "Username must be at least 3 characters"})
		}
		if n > 64 {
			c.Issue(map[string]any{"origin": "string", "code": "too_big", "maximum": 64, "inclusive": true, "path": []string{"username"}, "message": "Username too long"})
		}
		c.Regex("username", *name, "^[a-zA-Z0-9_-]+$", "Username can contain only letters, digits, underscore, and hyphen")
		in.Username = *name
	}
	in.ImportedToken = text("subscriptionToken", false)
	if t := in.ImportedToken; t != nil {
		c.Length("subscriptionToken", *t, 8, 64)
		c.Regex("subscriptionToken", *t, "^[A-Za-z0-9_-]+$", "Subscription token must be URL-safe (A-Z a-z 0-9 _ -)")
	}
	positive := httpjson.NumberRules{Int: true, Positive: true}
	in.TrafficLimitGb = c.integer("trafficLimitGb", positive)
	in.TrafficLimitStrategy = c.enumField("trafficLimitStrategy", updateStrategies(), false).Value
	in.ExpireDays = c.integer("expireDays", positive).Value
	parseDate := func(field string, raw *string) *time.Time {
		if raw == nil {
			return nil
		}
		if !updateDateTime.MatchString(*raw) {
			c.format(field, "datetime", updateDateTime, *raw, "Invalid ISO datetime")
			return nil
		}
		at, err := time.Parse(time.RFC3339Nano, *raw)
		if err != nil {
			return nil
		}
		return new(at.UTC().Truncate(time.Millisecond))
	}
	in.ExpireAt.Value = parseDate("expireAt", c.stringField("expireAt", nil).Value)
	if rawID := text("vlessUuid", false); rawID != nil {
		id, r := httpjson.ParseUUID("vlessUuid", *rawID)
		if r != nil {
			c.Issue(r.Fields["issues"].([]any)[0].(map[string]any))
		} else {
			in.VLESSID = &id
		}
	}
	in.CreatedAt = parseDate("createdAt", text("createdAt", false))
	in.SourceID = text("sourceId", false)
	if in.SourceID != nil {
		c.Length("sourceId", *in.SourceID, 0, 128)
	}
	parseUserOverrides(&c, &in.UpdateUserInput)
	return in, badRequest(&c.Check)
}

func parseBulkUser(raw any) (BulkInput, error) {
	var in BulkInput
	values, ok := raw.(map[string]any)
	c := updateCheck{values: values}
	if !ok {
		c.Issue(typeIssue([]any{}, "object", raw))
		return in, badRequest(&c.Check)
	}
	if _, set := values["userIds"]; !set {
		c.invalidType("userIds", "array", httpjson.AbsentBody{})
	}
	ids := updateArray(&c, "userIds", func(v *httpjson.Check, s string) (uuid.UUID, bool) {
		if !v.PermissiveUUID("userIds", s) {
			return uuid.Nil, false
		}
		return uuid.MustParse(s), true
	}, false)
	if ids != nil {
		in.UserIDs = *ids
		n := len(values["userIds"].([]any))
		switch {
		case n < 1:
			c.Issue(map[string]any{"origin": "array", "code": "too_small", "minimum": 1, "inclusive": true, "path": []string{"userIds"}, "message": "Too small: expected array to have >=1 items"})
		case n > 500:
			c.Issue(map[string]any{"origin": "array", "code": "too_big", "maximum": 500, "inclusive": true, "path": []string{"userIds"}, "message": "Too big: expected array to have <=500 items"})
		}
	}
	action, _ := values["action"].(string)
	if c.Enum("action", action, []string{"extend", "reset-traffic", "revoke", "delete", "enable", "disable"}) {
		in.Action = action
	}
	v, set := values["expireDays"]
	if set && v == nil {
		c.invalidType("expireDays", "number", v)
	} else {
		in.ExpireDays = c.integer("expireDays", httpjson.NumberRules{Int: true, Positive: true}).Value
	}
	if action == "extend" && !set && c.canRefine() {
		c.Issue(map[string]any{"code": "custom", "path": []string{"expireDays"}, "message": "extend needs expireDays"})
	}
	return in, badRequest(&c.Check)
}
