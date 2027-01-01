package squads

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type orderOutput struct {
	Body struct {
		IDs []uuid.UUID `json:"ids"`
	}
}

func writeFailure(err error) *httpjson.Answer {
	var r *kernel.Refusal
	if errors.As(err, &r) {
		switch r.Code {
		case "NOT_FOUND":
			return httpjson.Refused(404, r)
		case "PROTECTED":
			return httpjson.Refused(403, r)
		case "NAME_TAKEN", "SQUAD_ORDER_CONFLICT", "REFERENCED", "HOST_SELECTION_REQUIRED":
			return httpjson.Refused(409, r)
		case "EXIT_ACL_INVALID", "ROUTING_PRESET_NOT_FOUND":
			return httpjson.Refused(400, r)
		}
	}
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}

// RegisterWrites attaches squad CRUD and order edits to the authenticated write group.
func RegisterWrites(api huma.API, w *Writer) {
	const path = "/api/squads"
	tags := []string{"squads"}
	huma.Register(api, huma.Operation{OperationID: "createSquad", Method: "POST", Path: path, Tags: tags, Summary: "Create a squad", DefaultStatus: 201, RequestBody: squadSchema(true)}, func(ctx context.Context, _ *struct{}) (*oneOutput, error) {
		input, refused := parseWrite(ctx, true)
		if refused != nil {
			return nil, refused
		}
		row, err := w.mutate(ctx, uuid.New(), input, true, false)
		if err != nil {
			return nil, writeFailure(err)
		}
		return &oneOutput{Body: row}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "reorderSquads", Method: "PUT", Path: path + "/reorder", Tags: tags, Summary: "Save squad display order", RequestBody: requestSchema(map[string]*huma.Schema{"expectedIds": idListSchema(), "ids": idListSchema()}, "expectedIds", "ids")}, func(ctx context.Context, _ *struct{}) (*orderOutput, error) {
		obj, refused := objectBody(ctx)
		if refused != nil {
			return nil, refused
		}
		var c httpjson.Check
		expected := parseOrderIDs(&c, obj, "expectedIds")
		desired := parseOrderIDs(&c, obj, "ids")
		if expected != nil && desired != nil {
			set := make(map[uuid.UUID]bool, len(expected))
			for _, id := range expected {
				set[id] = true
			}
			same := len(set) == len(desired)
			for _, id := range desired {
				same = same && set[id]
			}
			if !same {
				customIssue(&c, []any{"ids"}, "Both orders must contain the same squad IDs")
			}
		}
		if r := c.Refusal(); r != nil {
			return nil, httpjson.Refused(400, r)
		}
		ids, err := w.reorder(ctx, expected, desired)
		if err != nil {
			return nil, writeFailure(err)
		}
		out := &orderOutput{}
		out.Body.IDs = ids
		return out, nil
	})
	huma.Register(api, huma.Operation{OperationID: "updateSquad", Method: "PUT", Path: path + "/{id}", Tags: tags, Summary: "Update squad settings and access", RequestBody: squadSchema(false)}, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, r := httpjson.ParsePermissiveUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		input, refused := parseWrite(ctx, false)
		if refused != nil {
			return nil, refused
		}
		row, err := w.mutate(ctx, id, input, false, false)
		if err != nil {
			return nil, writeFailure(err)
		}
		return &oneOutput{Body: row}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "deleteSquad", Method: "DELETE", Path: path + "/{id}", Tags: tags, Summary: "Delete squad and reassign orphaned members", DefaultStatus: 204}, func(ctx context.Context, in *oneInput) (*struct{}, error) {
		id, r := httpjson.ParsePermissiveUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		if _, err := w.mutate(ctx, id, writeInput{}, false, true); err != nil {
			return nil, writeFailure(err)
		}
		return nil, nil
	})
}

func requestSchema(properties map[string]*huma.Schema, required ...string) *huma.RequestBody {
	return &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object", Properties: properties, Required: required}}}}
}

func idListSchema() *huma.Schema {
	return &huma.Schema{Type: "array", Items: &huma.Schema{Type: "string", Format: "uuid"}}
}

func squadSchema(create bool) *huma.RequestBody {
	fields := map[string]*huma.Schema{
		"name":        {Type: "string", MinLength: new(1), MaxLength: new(64), Pattern: squadNamePattern},
		"description": {Type: "string", MaxLength: new(1000), Nullable: true}, "routingPreset": {Type: "string", Nullable: true, Enum: []any{"proxy-all", "ru-split", "cn-split", nil}},
		"customRoutingPresetId": {Type: "string", Nullable: true, Format: "uuid"}, "hwidDeviceLimit": {Type: "integer", Nullable: true, Minimum: new(1.0)},
		"profileIds": idListSchema(), "hostIds": idListSchema(), "policyIds": idListSchema(),
		"exitAcl": {Type: "array", Items: &huma.Schema{Type: "object", Required: []string{"cascadeId"}, Properties: map[string]*huma.Schema{"cascadeId": {Type: "string", Format: "uuid"}, "directionIds": idListSchema(), "exitNodeIds": idListSchema()}}},
	}
	if create {
		return requestSchema(fields, "name")
	}
	return requestSchema(fields)
}

func objectBody(ctx context.Context) (map[string]any, *httpjson.Answer) {
	body, parsed := httpjson.ParsedBody(ctx)
	if !parsed {
		return nil, writeFailure(errors.New("missing parser"))
	}
	obj, ok := body.(map[string]any)
	if !ok {
		var c httpjson.Check
		c.Issue(httpjson.BodyTypeIssue("object", []any{}, body))
		return nil, httpjson.Refused(400, c.Refusal())
	}
	return obj, nil
}

func customIssue(c *httpjson.Check, path []any, msg string) {
	c.Issue(map[string]any{"code": "custom", "path": path, "message": msg})
}

func readID(c *httpjson.Check, path []any, raw any, permissive bool) (uuid.UUID, bool) {
	s, ok := raw.(string)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("string", path, raw))
		return uuid.Nil, false
	}
	parse := httpjson.ParseUUID
	if permissive {
		parse = httpjson.ParsePermissiveUUID
	}
	id, r := parse("", s)
	if r == nil {
		return id, true
	}
	for _, item := range r.Fields["issues"].([]any) {
		issue := item.(map[string]any)
		issue["path"] = path
		c.Issue(issue)
	}
	return uuid.Nil, false
}

func requiredValue(obj map[string]any, key string) any {
	if value, ok := obj[key]; ok {
		return value
	}
	return httpjson.AbsentBody{}
}

func parseIDs(c *httpjson.Check, path []any, value any, permissive bool) []uuid.UUID {
	items, ok := value.([]any)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("array", path, value))
		return nil
	}
	ids := make([]uuid.UUID, 0, len(items))
	for i, v := range items {
		index := append(append([]any{}, path...), i)
		if id, ok := readID(c, index, v, permissive); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

func parseOrderIDs(c *httpjson.Check, obj map[string]any, key string) []uuid.UUID {
	path := []any{key}
	ids := parseIDs(c, path, requiredValue(obj, key), true)
	seen := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			customIssue(c, path, "Squad IDs must be unique")
			break
		}
		seen[id] = true
	}
	return ids
}

func parseACL(c *httpjson.Check, value any) []ExitEntry {
	items, ok := value.([]any)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("array", []any{"exitAcl"}, value))
		return nil
	}
	acl := make([]ExitEntry, 0, len(items))
	seen := make(map[string]bool)
	duplicate := false
	for i, item := range items {
		p := []any{"exitAcl", i}
		entry, ok := item.(map[string]any)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("object", p, item))
			continue
		}
		cid, valid := readID(c, []any{"exitAcl", i, "cascadeId"}, requiredValue(entry, "cascadeId"), false)
		r := ExitEntry{CascadeID: cid}
		dirs, hasDirs := entry["directionIds"]
		nodes, hasNodes := entry["exitNodeIds"]
		if hasDirs {
			r.DirectionIDs = parseIDs(c, []any{"exitAcl", i, "directionIds"}, dirs, false)
		}
		if hasNodes {
			r.ExitNodeIDs = parseIDs(c, []any{"exitAcl", i, "exitNodeIds"}, nodes, false)
		}
		if !hasDirs && !hasNodes && valid {
			customIssue(c, p, "exitAcl entry needs directionIds (or exitNodeIds)")
		}
		if valid {
			s := entry["cascadeId"].(string)
			duplicate = duplicate || seen[s]
			seen[s] = true
		}
		acl = append(acl, r)
	}
	if duplicate {
		customIssue(c, []any{"exitAcl"}, "One exitAcl entry per cascade")
	}
	return acl
}

// Cyrillic letters in U+0400..U+052F, excluding the thousands sign and combining marks.
const squadNamePattern = "^[A-Za-z\u0400-\u0481\u048A-\u052F0-9 _-]+$"

func parseWrite(ctx context.Context, create bool) (writeInput, *httpjson.Answer) {
	obj, err := objectBody(ctx)
	if err != nil {
		return writeInput{}, err
	}
	var c httpjson.Check
	var in writeInput
	if v, ok := obj["name"]; ok || create {
		if !ok {
			v = httpjson.AbsentBody{}
		}
		if name, ok := v.(string); ok {
			n := utf8.RuneCountInString(name)
			if n < 1 {
				c.Issue(map[string]any{"origin": "string", "code": "too_small", "minimum": 1, "inclusive": true, "path": []string{"name"}, "message": "Name is required"})
			}
			if n > 64 {
				c.Issue(map[string]any{"origin": "string", "code": "too_big", "maximum": 64, "inclusive": true, "path": []string{"name"}, "message": "Name too long"})
			}
			c.Regex("name", name, squadNamePattern, "Letters, digits, space, underscore, hyphen")
			in.Name = &name
		} else {
			c.Issue(httpjson.BodyTypeIssue("string", []any{"name"}, v))
		}
	}
	if value, ok := obj["description"]; ok {
		in.Description.Set = true
		if value != nil {
			if s, ok := value.(string); ok {
				c.Length("description", s, 0, 1000)
				in.Description.Value = &s
			} else {
				c.Issue(httpjson.BodyTypeIssue("string", []any{"description"}, value))
			}
		}
	}
	if value, ok := obj["routingPreset"]; ok {
		in.RoutingPreset.Set = true
		if value != nil {
			s, _ := value.(string)
			if c.Enum("routingPreset", s, []string{"proxy-all", "ru-split", "cn-split"}) {
				in.RoutingPreset.Value = &s
			}
		}
	}
	if v, ok := obj["customRoutingPresetId"]; ok {
		in.CustomPreset.Set = true
		if v != nil {
			if id, ok := readID(&c, []any{"customRoutingPresetId"}, v, false); ok {
				in.CustomPreset.Value = &id
			}
		}
	}
	if v, ok := obj["hwidDeviceLimit"]; ok {
		in.HWID.Set = true
		if v != nil {
			if n, ok := v.(json.Number); ok {
				if limit, ok := c.Number("hwidDeviceLimit", n.String(), httpjson.NumberRules{Int: true, Positive: true}); ok {
					if limit > math.MaxInt32 {
						in.HWIDOverflow = true
					} else {
						in.HWID.Value = new(int32(limit))
					}
				}
			} else {
				c.Issue(httpjson.BodyTypeIssue("number", []any{"hwidDeviceLimit"}, v))
			}
		}
	}
	if v, ok := obj["profileIds"]; ok {
		in.Profiles = parseIDs(&c, []any{"profileIds"}, v, false)
	}
	if v, ok := obj["hostIds"]; ok {
		in.Hosts = parseIDs(&c, []any{"hostIds"}, v, false)
	}
	if v, ok := obj["exitAcl"]; ok {
		in.ACL = parseACL(&c, v)
	}
	if v, ok := obj["policyIds"]; ok {
		in.Policies = parseIDs(&c, []any{"policyIds"}, v, false)
	}
	if in.RoutingPreset.Value != nil && in.CustomPreset.Value != nil {
		customIssue(&c, []any{"customRoutingPresetId"}, "routingPreset and customRoutingPresetId are both set: a user or a squad takes one preset, a built-in or an own one")
	}
	if r := c.Refusal(); r != nil {
		return writeInput{}, httpjson.Refused(400, r)
	}
	return in, nil
}
