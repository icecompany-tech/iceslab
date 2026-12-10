package srr

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type fields struct {
	httpjson.Check
	object map[string]any
}

func readFields(ctx context.Context) (*fields, *httpjson.Answer) {
	value, ok := httpjson.ParsedBody(ctx)
	if !ok {
		return nil, internalError()
	}
	c := &fields{}
	c.object, ok = value.(map[string]any)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("object", []any{}, value))
		return nil, c.failure()
	}
	return c, nil
}

func (c *fields) failure() *httpjson.Answer {
	if refused := c.Refusal(); refused != nil {
		return httpjson.Refused(400, refused)
	}
	return nil
}

func (c *fields) text(name string, maxLen int, required, trim bool) *string {
	value, set := c.object[name]
	if !set {
		if !required {
			return nil
		}
		value = httpjson.AbsentBody{}
	}
	s, ok := value.(string)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("string", []any{name}, value))
		return nil
	}
	if trim {
		s = strings.Trim(s, " \t\n\r\v\f\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff")
	}
	c.Length(name, s, 1, maxLen)
	return &s
}

func (c *fields) edit(create bool) (edit, *httpjson.Answer) {
	var in edit
	in.name = c.text("name", 64, create, false)
	in.pattern = c.text("uaPattern", 512, create, false)
	unavailable := false
	if in.pattern != nil {
		// The bound is already reported. Avoid compiling arbitrarily large input.
		if httpjson.UTF16Length(*in.pattern) <= 1024 {
			problem, err := mirror.RuleProblem(*in.pattern)
			unavailable = err != nil
			if problem != "" {
				c.Issue(map[string]any{"code": "custom", "path": []string{"uaPattern"}, "message": problem})
			}
		}
	}
	if v, ok := c.object["format"]; ok || create {
		s, _ := v.(string)
		if c.Enum("format", s, delivery.FormatNames()) {
			in.format = &s
		}
	}
	if v, ok := c.object["priority"]; ok {
		n, ok := v.(json.Number)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("number", []any{"priority"}, v))
		} else {
			if x, ok := c.Number("priority", n.String(), httpjson.NumberRules{Int: true, Min: new(0.0), Max: new(float64(highestPriority))}); ok {
				in.priority = new(int32(x))
			}
		}
	} else if create {
		in.priority = new(int32(100))
	}
	if v, ok := c.object["enabled"]; ok {
		b, ok := v.(bool)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("boolean", []any{"enabled"}, v))
		} else {
			in.enabled = &b
		}
	} else if create {
		in.enabled = new(true)
	}
	if v, ok := c.object["templateName"]; ok {
		in.setTemplate = true
		if v != nil {
			in.template = c.text("templateName", 64, true, true)
		}
	}
	if f := c.failure(); f != nil {
		return edit{}, f
	}
	if unavailable {
		return edit{}, matcherUnavailable()
	}
	return in, nil
}

type orderInput struct {
	ids    []uuid.UUID
	keys   []string
	refine bool
}

func (c *fields) ids(name string) orderInput {
	v, set := c.object[name]
	if !set {
		v = httpjson.AbsentBody{}
	}
	list, ok := v.([]any)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("array", []any{name}, v))
		return orderInput{}
	}
	order := orderInput{ids: make([]uuid.UUID, len(list)), keys: make([]string, len(list)), refine: true}
	seen := make(map[string]bool, len(list))
	duplicate := false
	for i, v := range list {
		path := []any{name, i}
		s, ok := v.(string)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("string", path, v))
			order.refine = false
			continue
		}
		id, refusal := httpjson.ParseUUID(name, s)
		if refusal != nil {
			issue := refusal.Fields["issues"].([]any)[0].(map[string]any)
			issue["path"] = path
			c.Issue(issue)
		} else {
			order.ids[i] = id
			s = id.String()
		}
		order.keys[i] = s
		if seen[s] {
			duplicate = true
		}
		seen[s] = true
	}
	if len(list) > highestPriority+1 {
		c.Issue(map[string]any{"origin": "array", "code": "too_big", "maximum": highestPriority + 1, "inclusive": true, "path": []string{name}, "message": "Too big: expected array to have <=10001 items"})
	}
	if duplicate && order.refine {
		c.Issue(map[string]any{"code": "custom", "path": []string{name}, "message": "Rule IDs must be unique"})
	}
	return order
}

func (c *fields) orders() ([]uuid.UUID, []uuid.UUID, *httpjson.Answer) {
	expected := c.ids("expectedIds")
	order := c.ids("ids")
	// Zod still applies refinements after an invalid UUID string. A type
	// error prevents refinement; invalid strings retain their original case.
	if expected.refine && order.refine {
		set := make(map[string]bool, len(expected.keys))
		for _, key := range expected.keys {
			set[key] = true
		}
		same := len(set) == len(order.keys)
		for _, key := range order.keys {
			if !set[key] {
				same = false
				break
			}
		}
		if !same {
			c.Issue(map[string]any{"code": "custom", "path": []string{"ids"}, "message": "Both orders must contain the same rule IDs"})
		}
	}
	return expected.ids, order.ids, c.failure()
}
