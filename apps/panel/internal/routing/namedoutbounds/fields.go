package namedoutbounds

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
)

type edit struct {
	name, kind, country *string
	setCountry          bool
	config              map[string]any
	configKeys          []string
}

func kinds() []string { return []string{"vless", "socks", "freedom", "blackhole"} }
func fingerprints() []string {
	return []string{"chrome", "firefox", "edge", "safari", "360", "qq", "ios", "android", "random", "randomized"}
}
func strict(c *edits.Input, keys, allowed []string) {
	var extra []string
	for _, k := range keys {
		if !slices.Contains(allowed, k) {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		prefix := "Unrecognized keys: "
		if len(extra) == 1 {
			prefix = "Unrecognized key: "
		}
		c.Issue(map[string]any{"code": "unrecognized_keys", "keys": extra, "path": []any{}, "message": prefix + edits.Quoted(extra)})
		c.Aborted = true
	}
}
func enum(c *edits.Input, obj map[string]any, key string, options []string) *string {
	s, _ := obj[key].(string)
	if !c.Enum(key, s, options) {
		c.Aborted = true
		return nil
	}
	return &s
}
func parseEdit(ctx context.Context, c *edits.Input, create bool) (edit, error) {
	var in edit
	if _, ok := c.Object["name"]; ok || create {
		in.name = c.Text(edits.Value(c.Object, "name"), []any{"name"}, false, 1, 64, "", "")
		if in.name != nil {
			c.Regex("name", *in.name, `^[a-z0-9][a-z0-9-]*$`, "lowercase letters, digits and hyphens, starting with a letter or digit")
		}
	}
	if _, ok := c.Object["type"]; ok || create {
		in.kind = enum(c, c.Object, "type", kinds())
	}
	if v, ok := c.Object["countryCode"]; ok {
		in.setCountry = true
		if v != nil {
			if x := c.Text(v, []any{"countryCode"}, false, 0, -1, "", ""); x != nil && c.Regex("countryCode", *x, `^[A-Za-z]{2}$`, "Invalid string: must match pattern /^[A-Za-z]{2}$/") {
				in.country = new(strings.ToUpper(*x))
			}
		}
	}
	if v, ok := c.Object["config"]; ok {
		var found bool
		in.config, found = v.(map[string]any)
		if !found {
			c.Type("record", []any{"config"}, v)
		}
		in.configKeys = httpjson.ParsedFieldKeys(ctx, "config")
	} else if create {
		in.config = map[string]any{}
	}
	strict(c, httpjson.ParsedObjectKeys(ctx), []string{"name", "type", "countryCode", "config"})
	if !create && !c.Aborted && in.kind != nil && in.config == nil {
		c.Custom([]any{"config"}, "a new type needs its config in the same save")
	}
	if r := c.Refusal(); r != nil {
		return in, fmt.Errorf("invalid named outbound: %w", r)
	}
	return in, nil
}
func parseConfig(kind string, obj map[string]any, keys []string, create bool) (map[string]any, error) {
	c := &edits.Input{Object: obj}
	out := make(map[string]any, len(obj))
	var supported []string
	switch kind {
	case "socks", "vless":
		supported = []string{"server", "port"}
		host := func(k string, v any) {
			x := c.Text(v, []any{k}, false, 1, 253, "", "")
			if x != nil {
				c.Regex(k, *x, `^[A-Za-z0-9.:-]+$`, "a hostname, an IPv4 or an IPv6 address")
				out[k] = *x
			}
		}
		host("server", edits.Value(obj, "server"))
		if n, ok := obj["port"].(json.Number); ok {
			if v, good := c.Number("port", string(n), httpjson.NumberRules{Int: true, Min: new(1.0), Max: new(65535.0)}); good {
				out["port"] = int(v)
			} else if strings.ContainsAny(string(n), ".eE") {
				c.Aborted = true
			}
		} else {
			c.Type("number", []any{"port"}, edits.Value(obj, "port"))
		}
		if kind == "socks" {
			supported = append(supported, "username", "password")
			for _, k := range []string{"username", "password"} {
				if v, ok := obj[k]; ok {
					if s := c.Text(v, []any{k}, false, 1, 255, "", ""); s != nil {
						out[k] = *s
					}
				}
			}
			strict(c, keys, supported)
			_, user := obj["username"]
			_, pass := obj["password"]
			if !c.Aborted && user != pass {
				c.Custom([]any{"password"}, "username and password go together")
			}
			break
		}
		supported = append(supported, "uuid", "flow", "security", "sni", "fingerprint", "alpn", "realityPublicKey", "realityShortId")
		if v, ok := obj["uuid"].(string); ok {
			out["uuid"] = v
			if _, bad := httpjson.ParseUUID("uuid", v); bad != nil {
				for _, i := range bad.Fields["issues"].([]any) {
					c.Issue(i.(map[string]any))
				}
			}
		} else {
			c.Type("string", []any{"uuid"}, edits.Value(obj, "uuid"))
		}
		out["flow"] = nil
		if v := obj["flow"]; v != nil {
			if v != "xtls-rprx-vision" {
				c.Aborted = true
				c.Issue(map[string]any{"code": "invalid_value", "values": []string{"xtls-rprx-vision"}, "path": []any{"flow"}, "message": "Invalid input: expected \"xtls-rprx-vision\""})
			} else {
				out["flow"] = v
			}
		}
		security := enum(c, obj, "security", []string{"none", "tls", "reality"})
		if security != nil {
			out["security"] = *security
		}
		if v, ok := obj["sni"]; ok {
			host("sni", v)
		}
		if _, ok := obj["fingerprint"]; ok {
			if v := enum(c, obj, "fingerprint", fingerprints()); v != nil {
				out["fingerprint"] = *v
			}
		}
		if v, ok := obj["alpn"]; ok {
			out["alpn"] = c.Strings(v, []any{"alpn"}, false, 0, 8, 32, "")
		}
		for _, x := range []struct{ k, re, msg string }{{"realityPublicKey", `^[A-Za-z0-9_-]{43}$`, "a REALITY public key, 43 base64url characters"}, {"realityShortId", `^([0-9a-f]{2}){0,8}$`, "a REALITY short id, 0-16 hex characters in pairs"}} {
			if v, ok := obj[x.k]; ok {
				if s := c.Text(v, []any{x.k}, false, 0, -1, "", ""); s != nil {
					c.Regex(x.k, *s, x.re, x.msg)
					out[x.k] = *s
				}
			}
		}
		strict(c, keys, supported)
		if !c.Aborted {
			say := func(k, msg string) { c.Custom([]any{k}, msg) }
			if *security == "reality" {
				if out["realityPublicKey"] == nil || out["realityPublicKey"] == "" {
					say("realityPublicKey", "REALITY needs the server public key")
				}
				if _, ok := out["realityShortId"]; !ok {
					say("realityShortId", "REALITY needs a short id (it may be empty)")
				}
				if out["sni"] == nil || out["sni"] == "" {
					say("sni", "REALITY needs the server name it poses as")
				}
			} else {
				if _, ok := out["realityPublicKey"]; ok {
					say("realityPublicKey", "only with security reality")
				}
				if _, ok := out["realityShortId"]; ok {
					say("realityShortId", "only with security reality")
				}
			}
			if out["flow"] != nil && *security == "none" {
				say("flow", "xtls-rprx-vision needs security tls or reality")
			}
			if *security == "none" && (out["sni"] != nil && out["sni"] != "" || out["fingerprint"] != nil || out["alpn"] != nil) {
				say("security", "sni, fingerprint and alpn mean something only with tls or reality")
			}
		}
	case "freedom", "blackhole":
		strict(c, keys, nil)
	default:
		return nil, fmt.Errorf("unsupported stored outbound type")
	}
	if bad := c.Refusal(); bad != nil {
		var messages []string
		issues := bad.Fields["issues"].([]any)
		for i, item := range issues {
			info := item.(map[string]any)
			path := []any{"config"}
			switch inner := info["path"].(type) {
			case []any:
				path = append(path, inner...)
			case []string:
				for _, p := range inner {
					path = append(path, p)
				}
			}
			info["path"] = path
			if !create {
				parts := make([]string, len(path))
				for j, p := range path {
					parts[j] = fmt.Sprint(p)
				}
				messages = append(messages, strings.Join(parts, ".")+": "+info["message"].(string))
				issues[i] = map[string]any{"path": path, "message": info["message"]}
			}
		}
		if !create {
			bad.Code = "VALIDATION"
			bad.Message = strings.Join(messages, "; ")
		}
		return nil, fmt.Errorf("validate outbound config: %w", bad)
	}
	return out, nil
}
