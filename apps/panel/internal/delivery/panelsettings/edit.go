package panelsettings

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/publicsub"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	whatwg "github.com/nlnwa/whatwg-url/url"
)

type updateSettingsReply struct {
	OK      bool     `json:"ok"`
	Updated []string `json:"updated"`
}

func RegisterEdit(api huma.API, save func(context.Context, []appsettings.Edit) error) {
	huma.Register(api, huma.Operation{OperationID: "updatePanelSettings", Method: http.MethodPut, Path: "/api/settings", Summary: "Save operator settings"}, func(ctx context.Context, _ *struct{}) (*struct{ Body updateSettingsReply }, error) {
		body, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, fmt.Errorf("missing settings request parser")
		}
		edits, err := parseEdits(body)
		if err != nil {
			return nil, err
		}
		if err := save(ctx, edits); err != nil {
			return nil, fmt.Errorf("persist settings: %w", err)
		}
		keys := make([]string, len(edits))
		for i, e := range edits {
			keys[i] = e.Key
		}
		return &struct{ Body updateSettingsReply }{updateSettingsReply{true, keys}}, nil
	})
}

func parseEdits(body any) ([]appsettings.Edit, error) {
	var check httpjson.Check
	obj, ok := body.(map[string]any)
	if !ok {
		check.Issue(httpjson.BodyTypeIssue("object", []any{}, body))
		return nil, fmt.Errorf("invalid settings body: %w", httpjson.Refused(400, check.Refusal()))
	}
	edits := make([]appsettings.Edit, 0, len(obj))
	for _, k := range editableKeys() {
		v, ok := obj[k]
		if !ok {
			continue
		}
		value := settingValue(&check, k, v)
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("encode setting: %w", err)
		}
		edits = append(edits, appsettings.Edit{Key: k, Value: raw})
	}
	if ref := check.Refusal(); ref != nil {
		return nil, fmt.Errorf("invalid settings: %w", httpjson.Refused(400, ref))
	}
	return edits, nil
}

func settingValue(c *httpjson.Check, key string, v any) any {
	path := []any{key}
	if v == nil {
		switch key {
		case "subscriptionProfileTitle", "subscriptionSupportUrl", "subscriptionAnnounceTemplate", "subscriptionCustomRoutingRules", "subscriptionCustomDomainLists", "subscriptionPageLocale", "subscriptionPageApps", "subscriptionDeadTexts", "subscriptionPublicHost":
			return nil
		}
	}
	switch key {
	case "brandName", "subscriptionProfileTitle", "subscriptionAnnounceTemplate", "subscriptionPublicHost", "subscriptionSupportUrl":
		s, ok := v.(string)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("string", path, v))
			return nil
		}
		switch key {
		case "brandName":
			c.Length(key, s, 1, 64)
		case "subscriptionProfileTitle":
			c.Length(key, s, 1, 128)
		case "subscriptionAnnounceTemplate":
			c.Length(key, s, 0, 512)
		case "subscriptionPublicHost":
			c.Length(key, s, 0, 253)
			if appsettings.NormalizeSubscriptionHost(s) == "" {
				c.Issue(map[string]any{"code": "custom", "path": path, "message": "Host only, with an optional port between 1 and 65535. No path or trailing slash."})
			}
		case "subscriptionSupportUrl":
			if _, err := whatwg.Parse(s); err != nil {
				c.Issue(map[string]any{"code": "invalid_format", "format": "url", "path": path, "message": "Invalid URL"})
				return nil
			}
			s = publicsub.NormalizeSupportURL(s)
			if s == "" {
				c.Issue(map[string]any{"code": "custom", "path": path, "message": "use a valid http://, https:// or tg:// URL"})
			} else {
				c.Length(key, s, 0, 255)
			}
		}
		return s
	case "subscriptionUpdateIntervalHours", "subscriptionEntryPoolSize":
		n, ok := v.(json.Number)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("number", path, v))
			return nil
		}
		lo, hi := 0., 64.
		if key == "subscriptionUpdateIntervalHours" {
			lo, hi = 1, 168
		}
		i, _ := c.Number(key, n.String(), httpjson.NumberRules{Int: true, Min: &lo, Max: &hi})
		return i
	case "subscriptionTlsFragment":
		if _, ok := v.(bool); !ok {
			c.Issue(httpjson.BodyTypeIssue("boolean", path, v))
		}
		return v
	case "subscriptionRoutingPreset", "defaultLocale", "subscriptionPageLocale", "subscriptionLinkShape":
		options := []string{"ru", "en"}
		switch key {
		case "subscriptionRoutingPreset":
			options = appsettings.BuiltInPresets()
		case "subscriptionLinkShape":
			options = []string{"per-node", "per-exit"}
		}
		value, _ := v.(string)
		c.Enum(key, value, options)
		return value
	case "subscriptionDefaultFormat":
		options := strings.Fields("plain json clash singbox xrayjson xrayjson-array xkeen surge quantumultx loon")
		s, _ := v.(string)
		if !slices.Contains(options, s) {
			c.Issue(map[string]any{"code": "invalid_value", "values": options, "path": path, "message": "not a format the bare link can default to. Available: " + strings.Join(options, ", ")})
		}
		return s
	case "subscriptionPageApps":
		list, ok := v.([]any)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("array", path, v))
			return nil
		}
		options := subpage.AppOptions()
		out := make([]string, 0, len(options))
		for i, a := range list {
			id, _ := a.(string)
			if !slices.ContainsFunc(options, func(app subpage.AppOption) bool { return app.ID == id }) {
				c.Issue(map[string]any{"code": "custom", "path": []any{key, i}, "message": "Invalid input"})
				continue
			}
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
		boundArray(c, path, len(list), len(options))
		return out
	case "subscriptionCustomRoutingRules":
		list, ok := v.([]any)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("array", path, v))
			return nil
		}
		for i, rule := range list {
			if _, ok := rule.(map[string]any); !ok {
				c.Issue(httpjson.BodyTypeIssue("record", []any{key, i}, rule))
			}
		}
		boundArray(c, path, len(list), 50)
		return list
	case "subscriptionCustomDomainLists", "subscriptionDeadTexts":
		return nestedSettings(c, key, v)
	}
	return nil
}

func boundArray(c *httpjson.Check, path []any, n, maxLen int) {
	if n > maxLen {
		c.Issue(map[string]any{"code": "too_big", "origin": "array", "maximum": maxLen, "inclusive": true, "path": path, "message": fmt.Sprintf("Too big: expected array to have <=%d items", maxLen)})
	}
}

func boundedText(c *httpjson.Check, path []any, v any, minLen, maxLen int) {
	s, ok := v.(string)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("string", path, v))
		return
	}
	n := utf8.RuneCountInString(s)
	if n < minLen {
		c.Issue(map[string]any{"code": "too_small", "origin": "string", "minimum": minLen, "inclusive": true, "path": path, "message": fmt.Sprintf("Too small: expected string to have >=%d characters", minLen)})
	}
	if n > maxLen {
		c.Issue(map[string]any{"code": "too_big", "origin": "string", "maximum": maxLen, "inclusive": true, "path": path, "message": fmt.Sprintf("Too big: expected string to have <=%d characters", maxLen)})
	}
}

func nestedSettings(c *httpjson.Check, key string, v any) map[string]any {
	obj, ok := v.(map[string]any)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("object", []any{key}, v))
		return nil
	}
	out := make(map[string]any)
	if key == "subscriptionCustomDomainLists" {
		for _, kind := range []string{"direct", "proxy", "block"} {
			x, exists := obj[kind]
			if !exists {
				continue
			}
			list, ok := x.([]any)
			if !ok {
				c.Issue(httpjson.BodyTypeIssue("array", []any{key, kind}, x))
				continue
			}
			for i, domain := range list {
				boundedText(c, []any{key, kind, i}, domain, 1, 253)
			}
			boundArray(c, []any{key, kind}, len(list), 500)
			out[kind] = list
		}
		return out
	}
	for _, state := range []string{"expired", "limited", "disabled"} {
		x, exists := obj[state]
		if !exists {
			continue
		}
		texts, ok := x.(map[string]any)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("object", []any{key, state}, x))
			continue
		}
		kept := map[string]any{}
		for _, lang := range []string{"ru", "en"} {
			if text, set := texts[lang]; set {
				boundedText(c, []any{key, state, lang}, text, 0, 400)
				kept[lang] = text
			}
		}
		out[state] = kept
	}
	return out
}
