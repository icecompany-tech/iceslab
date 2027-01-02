// Package profileinput parses the operator's create-profile intent. Catalog
// writes, generated keys, authorization and revisions belong to the caller.
package profileinput

import (
	"fmt"
	"strings"
)

type Create struct {
	Name, Protocol      string
	Description, Engine *string
	AwgProtocol         *int
	Enabled             bool
	Config              map[string]any
	RevisionSource      *string
}

func ptr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}
func protocols() []string {
	return strings.Fields("hysteria xray amneziawg naive shadowsocks mtproto mieru tuic anytls shadowtls")
}
func awg(c *ctx, p []any, v any) any {
	if v == float64(1) || v == float64(3) {
		return v
	}
	c.add(p, "invalid_value", "Invalid option: expected one of 1|3", Issue{"values": []int{1, 3}})
	return nil
}
func name(c *ctx, p []any, v any) any {
	n := len(c.issues)
	out := checked(text(), limit("min_length", 1, true), limit("max_length", 64, true), format("regex", "^[a-zA-Z0-9._-]+$", "Letters, digits, dot, underscore, hyphen"))(c, p, v)
	for _, i := range c.issues[n:] {
		switch i["code"] {
		case "too_small":
			i["message"] = "Name is required"
		case "too_big":
			i["message"] = "Name too long"
		}
	}
	return out
}
func Parse(body []byte) (Create, error) {
	raw, e := decode(body)
	if e != nil {
		return Create{}, &ValidationError{[]Issue{{"code": "invalid_format", "path": []any{}, "message": "Invalid JSON"}}}
	}
	c := new(ctx)
	root := []any{}
	base := fields(field{"name", name}, field{"description", optional(nullable(checked(text(), limit("max_length", 500, true))))}, field{"enabled", withDefault(boolean(), true)}, field{"engine", optional(nullable(enum("xray", "hysteria", "singbox")))}, field{"awgProtocol", optional(nullable(awg))})(c, root, raw)
	m, ok := raw.(map[string]any)
	if !ok {
		c.wrong(root, "object", raw)
		return Create{}, &ValidationError{c.issues}
	}
	protocol, _ := m["protocol"].(string)
	r := configRule(protocol)
	if r == nil {
		opts := protocols()
		c.add([]any{"protocol"}, "invalid_union", "Invalid discriminator value. Expected '"+strings.Join(opts, "' | '")+"'", Issue{"errors": []any{}, "note": "No matching discriminator", "discriminator": "protocol", "options": opts})
		return Create{}, &ValidationError{c.issues}
	}
	input, ok := m["config"]
	if !ok {
		input = absent{}
	}
	if obj, ok := input.(map[string]any); ok {
		if issue := XHTTPIssue(protocol, obj, nil); issue != nil {
			return Create{}, &ValidationError{[]Issue{issue}}
		}
	}
	cfg := parseConfig(c, protocol, r, input)
	b := base.(map[string]any)
	engine := ptr(b["engine"])
	if !blocked(c.issues) {
		engineChecks(c, protocol, engine, cfg)
		if b["awgProtocol"] != nil && protocol != "amneziawg" {
			c.add([]any{"awgProtocol"}, "custom", "awgProtocol is for amneziawg profiles only", nil)
		}
	}
	if len(c.issues) > 0 {
		return Create{}, &ValidationError{c.issues}
	}
	result := Create{Name: b["name"].(string), Protocol: protocol, Config: cfg, Enabled: b["enabled"].(bool), Description: ptr(b["description"]), Engine: engine}
	if n, ok := b["awgProtocol"].(float64); ok {
		x := int(n)
		result.AwgProtocol = &x
	}
	switch m["revisionSource"] {
	case "form", "console", "recipe", "import":
		result.RevisionSource = ptr(m["revisionSource"])
	}
	return result, nil
}
func plain(c map[string]any) bool { return c["subprotocol"] == "socks" || c["subprotocol"] == "http" }
func checkObfuscation(c *ctx, cfg map[string]any) {
	o, ok := cfg["obfuscation"].(map[string]any)
	if !ok {
		return
	}
	ks := []string{"h1", "h2", "h3", "h4"}
	for i, a := range ks {
		for _, b := range ks[i+1:] {
			if o[a] == o[b] {
				c.add([]any{"config", "obfuscation", b}, "custom", fmt.Sprintf("H1-H4 must be pairwise distinct (%s equals %s)", a, b), nil)
			}
		}
	}
	a, _ := o["s1"].(float64)
	b, _ := o["s2"].(float64)
	if a+56 == b {
		c.add([]any{"config", "obfuscation", "s2"}, "custom", "s1 + 56 must not equal s2 (recreates the vanilla WireGuard handshake length, making the flow detectable)", nil)
	}
}
func engineChecks(c *ctx, p string, engine *string, cfg map[string]any) {
	if p == "xray" && cfg["subprotocol"] == "vmess" && cfg["security"] == "reality" {
		c.add([]any{"config", "security"}, "custom", "vmess has no REALITY: choose security tls or none (a vmess profile that names no security is none)", nil)
	}
	if engine == nil {
		return
	}
	e := *engine
	valid := false
	switch p {
	case "xray", "shadowsocks":
		valid = e == "xray" || e == "singbox"
	case "hysteria":
		valid = e == "hysteria" || e == "singbox"
	case "tuic", "anytls", "shadowtls":
		valid = e == "singbox"
	}
	if !valid {
		c.add([]any{"engine"}, "custom", fmt.Sprintf("engine %q is not valid for protocol %q", e, p), nil)
	}
	if p != "xray" || e != "singbox" {
		return
	}
	if plain(cfg) {
		c.add([]any{"engine"}, "custom", "socks and http are served by the xray engine only", nil)
		return
	}
	names, _ := cfg["realityServerNames"].([]any)
	field := ""
	switch {
	case cfg["security"] != "reality":
		field = "security"
	case cfg["realityMode"] == "self-steal":
		field = "realityMode"
	case cfg["network"] != "raw":
		field = "network"
	case len(names) > 1:
		field = "realityServerNames"
	default:
		for _, f := range []string{"tcpUserTimeout", "tcpKeepAliveIdle", "tcpKeepAliveInterval"} {
			if cfg[f] != nil {
				field = f
				break
			}
		}
	}
	if field != "" {
		c.add([]any{"config", field}, "custom", "sing-box serves the xray family only as REALITY over raw with one server name; use the xray engine for TLS, none, self-steal, several server names, other transports and socket options", Issue{"params": Issue{"code": "SINGBOX_XRAY_FAMILY"}})
	}
}

func parseConfig(c *ctx, protocol string, r rule, input any) map[string]any {
	if obj, ok := input.(map[string]any); ok && protocol == "xray" && obj["subprotocol"] == "vmess" {
		if _, ok := obj["security"]; !ok {
			obj["security"] = "none"
		}
	}
	start := len(c.issues)
	cfg, _ := r(c, []any{"config"}, input).(map[string]any)
	local := c.issues[start:]
	if cfg != nil && !blocked(local) {
		switch protocol {
		case "amneziawg":
			checkObfuscation(c, cfg)
		case "shadowsocks":
			// Both engines use a multi-user inbound. ShadowTLS has a separate single-key inner listener.
			if cfg["method"] == "2022-blake3-chacha20-poly1305" {
				c.add([]any{"config", "method"}, "custom", "Multi-user Shadowsocks 2022 requires AES-128-GCM or AES-256-GCM", nil)
			}
		case "xray":
			if plain(cfg) {
				for _, f := range []struct{ k, want string }{{"security", "none"}, {"network", "raw"}} {
					if cfg[f.k] != f.want {
						c.add([]any{"config", f.k}, "custom", fmt.Sprintf("subprotocol %s takes %s %q only (got %q)", cfg["subprotocol"], f.k, f.want, cfg[f.k]), nil)
					}
				}
				cfg = map[string]any{"subprotocol": cfg["subprotocol"], "security": "none", "network": "raw"}
			}
		}
	}
	return cfg
}
