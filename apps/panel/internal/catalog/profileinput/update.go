package profileinput

import (
	"fmt"
	"strings"
)

// Edit retains presence independently of null for the fields a PUT can clear.
type Edit map[string]any

func ParseEdit(raw any) (Edit, error) {
	raw = jsNumbers(raw)
	c := new(ctx)
	v := fields(field{"name", optional(name)}, field{"description", optional(nullable(checked(text(), limit("max_length", 500, true))))}, field{"enabled", optional(boolean())}, field{"engine", optional(nullable(enum("xray", "hysteria", "singbox")))}, field{"awgProtocol", optional(nullable(awg))})(c, []any{}, raw)
	if len(c.issues) > 0 {
		return nil, &ValidationError{c.issues}
	}
	out := Edit(v.(map[string]any))
	if config, ok := raw.(map[string]any)["config"]; ok {
		out["config"] = config
	}
	return out, nil
}

// ConfigForEdit uses the stored protocol; update's config is not a tagged union.
func ConfigForEdit(protocol string, input any) (map[string]any, error) {
	c := new(ctx)
	r := configRule(protocol)
	if r == nil {
		return nil, fmt.Errorf("unknown profile protocol")
	}
	if obj, ok := input.(map[string]any); ok {
		if issue := XHTTPIssue(protocol, obj, nil); issue != nil {
			return nil, &ValidationError{[]Issue{issue}}
		}
	}
	cfg := parseConfig(c, protocol, r, input)
	// The service parses the config itself and reports config-schema paths
	// relative to its own root. The VMess/REALITY refinement is a service issue.
	for _, i := range c.issues {
		if p, ok := i["path"].([]any); ok && len(p) > 0 && p[0] == "config" {
			i["path"] = p[1:]
		}
	}
	if len(c.issues) == 0 && protocol == "xray" && cfg["subprotocol"] == "vmess" && cfg["security"] == "reality" {
		c.add([]any{"config", "security"}, "custom", "vmess has no REALITY: choose security tls or none (a vmess profile that names no security is none)", nil)
	}
	if len(c.issues) > 0 {
		return nil, &ValidationError{c.issues}
	}
	return cfg, nil
}
func KnownProtocol(protocol string) bool {
	for _, n := range protocols() {
		if protocol == n {
			return true
		}
	}
	return false
}
func ValidEngine(p string, engine *string) bool {
	if engine == nil {
		return true
	}
	var allowed string
	switch p {
	case "xray", "shadowsocks":
		allowed = "xray singbox"
	case "hysteria":
		allowed = "hysteria singbox"
	case "tuic", "anytls", "shadowtls":
		allowed = "singbox"
	}
	for _, n := range strings.Fields(allowed) {
		if n == *engine {
			return true
		}
	}
	return false
}
