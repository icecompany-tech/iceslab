package app

import "github.com/danielgtaylor/huma/v2"

const hostUUIDPattern = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`

func hostUUID() *huma.Schema {
	return &huma.Schema{Type: "string", Format: "uuid", Pattern: hostUUIDPattern}
}

func hostText(min, max int, nullable bool) *huma.Schema {
	schema := &huma.Schema{Type: "string", MinLength: &min, Nullable: nullable}
	if max > 0 {
		schema.MaxLength = &max
	}
	return schema
}

func hostInt(min, max float64) *huma.Schema {
	return &huma.Schema{Type: "integer", Minimum: &min, Maximum: &max}
}

func hostNullableInt(min, max float64) *huma.Schema {
	schema := hostInt(min, max)
	schema.Nullable = true
	return schema
}

func hostEnum(values ...string) *huma.Schema {
	options := make([]any, len(values))
	for i, value := range values {
		options[i] = value
	}
	return &huma.Schema{Type: "string", Enum: options}
}

func hostStringList(maxItems, maxLength int, values []string) *huma.Schema {
	items := &huma.Schema{Type: "string", MinLength: new(1)}
	if maxLength > 0 {
		items.MaxLength = &maxLength
	}
	if len(values) > 0 {
		items.Enum = make([]any, len(values))
		for i, value := range values {
			items.Enum[i] = value
		}
	}
	schema := &huma.Schema{Type: "array", Items: items}
	if maxItems > 0 {
		schema.MaxItems = &maxItems
	}
	return schema
}

func hostWriteFields(update bool) map[string]*huma.Schema {
	formats := []string{"plain", "raw", "json", "clash", "mihomo", "stash", "clash-legacy", "singbox", "wgconf", "amneziavpn", "xrayjson", "xrayjson-array", "xkeen", "outline", "surge", "quantumultx", "loon"}
	fields := map[string]*huma.Schema{
		"remark":              hostText(1, 64, false),
		"priority":            hostInt(0, 1000),
		"enabled":             {Type: "boolean"},
		"addressOverride":     hostText(1, 253, true),
		"portOverride":        hostNullableInt(1, 65535),
		"sniOverride":         hostText(1, 253, true),
		"hostHeaderOverride":  hostText(1, 253, true),
		"pathOverride":        hostText(1, 253, true),
		"fingerprintOverride": {Type: "string", Enum: []any{"chrome", "firefox", "safari", "ios", "android", "edge", "random", nil}, Nullable: true},
		"alpn":                hostStringList(8, 16, nil),
		"allowInsecure":       {Type: "boolean"},
		"securityLayer":       hostEnum("default", "tls", "none"),
		"disableForFormats":   hostStringList(0, 0, formats),
		"serverDescription":   hostText(1, 200, true),
		"isHidden":            {Type: "boolean"},
	}
	if update {
		fields["port"] = hostInt(1, 65535)
		fields["portMove"] = hostEnum("host", "binding")
		fields["confirmSharedPort"] = &huma.Schema{Type: "boolean"}
		return fields
	}
	fields["bindingId"] = hostUUID()
	fields["profileId"] = hostUUID()
	fields["nodeId"] = hostUUID()
	fields["port"] = hostInt(1, 65535)
	return fields
}

func hostCreateRequestBody() *huma.RequestBody {
	fields := hostWriteFields(false)
	schema := &huma.Schema{Type: "object", Properties: fields, AnyOf: []*huma.Schema{
		{Required: []string{"bindingId"}},
		{Required: []string{"profileId", "nodeId", "port"}},
	}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}

func hostUpdateRequestBody() *huma.RequestBody {
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object", Properties: hostWriteFields(true)}}}}
}
