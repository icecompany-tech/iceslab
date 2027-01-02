// Package hostinput parses the operator intent for POST /api/hosts.
// It does not select a binding or perform any authorization or storage.
package hostinput

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"

	"unicode/utf8"
)

type Create struct {
	BindingID           *string  `json:"bindingId,omitempty"`
	ProfileID           *string  `json:"profileId,omitempty"`
	NodeID              *string  `json:"nodeId,omitempty"`
	Port                *int     `json:"port,omitempty"`
	Remark              string   `json:"remark"`
	Priority            int      `json:"priority"`
	Enabled             bool     `json:"enabled"`
	AddressOverride     *string  `json:"addressOverride,omitempty"`
	PortOverride        *int     `json:"portOverride,omitempty"`
	SNIOverride         *string  `json:"sniOverride,omitempty"`
	HostHeaderOverride  *string  `json:"hostHeaderOverride,omitempty"`
	PathOverride        *string  `json:"pathOverride,omitempty"`
	FingerprintOverride *string  `json:"fingerprintOverride,omitempty"`
	ALPN                []string `json:"alpn"`
	AllowInsecure       bool     `json:"allowInsecure"`
	SecurityLayer       string   `json:"securityLayer"`
	DisableForFormats   []string `json:"disableForFormats"`
	ServerDescription   *string  `json:"serverDescription,omitempty"`
	IsHidden            bool     `json:"isHidden"`
}
type Issue map[string]any
type ValidationError struct{ Issues []Issue }

func (*ValidationError) Error() string { return "Invalid input" }

type validator struct {
	ValidationError
	abort bool
}

func (c *validator) add(p []any, code, msg string, i Issue) {
	if i == nil {
		i = Issue{}
	}
	i["code"] = code
	i["message"] = msg
	i["path"] = p
	c.Issues = append(c.Issues, i)
}
func kind(v any) string {
	switch v.(type) {
	case float64:
		return "number"
	case string:
		return "string"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "null"
}
func (c *validator) wrong(p []any, t string, v any) {
	m := Issue{"expected": t}
	if t == "int" {
		m["format"] = "safeint"
	}
	c.add(p, "invalid_type", "Invalid input: expected "+t+", received "+kind(v), m)
	c.abort = true
}
func (c *validator) bound(p []any, origin string, n int64, small bool) {
	msg, key, op, code := "big", "maximum", "<=", "too_big"
	if small {
		msg, key, op, code = "small", "minimum", ">=", "too_small"
	}
	verb, unit := "be", ""
	switch origin {
	case "array":
		verb, unit = "have", " items"
	case "string":
		verb, unit = "have", " characters"
	}
	m := Issue{"origin": origin, key: n, "inclusive": true}
	if origin == "int" {
		m["note"] = "Integers must be within the safe integer range."
	}
	c.add(p, code, fmt.Sprintf("Too %s: expected %s to %s %s%d%s", msg, origin, verb, op, n, unit), m)
}
func (c *validator) text(p []any, v any, min, max int) *string {
	s, ok := v.(string)
	if !ok {
		c.wrong(p, "string", v)
		return nil
	}
	n := utf8.RuneCountInString(s)
	if n < min {
		c.bound(p, "string", int64(min), true)
	}
	if max > 0 && n > max {
		c.bound(p, "string", int64(max), false)
	}
	return &s
}

const uuidPattern = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`

var uuidRE = regexp.MustCompile(uuidPattern)

func (c *validator) uuid(p []any, v any) *string {
	s := c.text(p, v, 0, 0)
	if s != nil && !uuidRE.MatchString(*s) {
		c.add(p, "invalid_format", "Invalid UUID", Issue{"origin": "string", "format": "uuid", "pattern": "/" + uuidPattern + "/"})
	}
	return s
}
func (c *validator) integer(p []any, v any, min, max int) *int {
	n, ok := v.(float64)
	if !ok {
		c.wrong(p, "number", v)
		return nil
	}
	if n != math.Trunc(n) {
		c.wrong(p, "int", v)
		return nil
	}
	const safe = 9007199254740991
	if n > safe {
		c.bound(p, "int", safe, false)
	} else if n < -safe {
		c.bound(p, "int", -safe, true)
	}
	if n < float64(min) {
		c.bound(p, "number", int64(min), true)
		return nil
	}
	if n > float64(max) {
		c.bound(p, "number", int64(max), false)
		return nil
	}
	i := int(n)
	return &i
}
func (c *validator) boolean(p []any, v any) bool {
	b, ok := v.(bool)
	if !ok {
		c.wrong(p, "boolean", v)
	}
	return b
}
func (c *validator) enum(p []any, v any, opts string) *string {
	vals := strings.Fields(opts)
	for _, s := range vals {
		if v == s {
			return &s
		}
	}
	c.abort = true
	c.add(p, "invalid_value", `Invalid option: expected one of "`+strings.Join(vals, `"|"`)+`"`, Issue{"values": vals})
	return nil
}

const formats = "plain raw json clash mihomo stash clash-legacy singbox wgconf amneziavpn xrayjson xrayjson-array xkeen outline surge quantumultx loon"

func (c *validator) array(k string, v any) []string {
	p := []any{k}
	a, ok := v.([]any)
	if !ok {
		c.wrong(p, "array", v)
		return nil
	}
	if k == "alpn" && len(a) > 8 {
		c.bound(p, "array", 8, false)
		c.abort = true
		return nil
	}
	out := make([]string, 0, len(a))
	for i, x := range a {
		var s *string
		if k == "alpn" {
			s = c.text([]any{k, i}, x, 1, 16)
		} else {
			s = c.enum([]any{k, i}, x, formats)
		}
		if s != nil {
			out = append(out, *s)
		}
	}
	return out
}
func description(s string) string {
	const space = "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"
	switch {
	case strings.Trim(s, space) == "":
		return "serverDescription is empty: send null to clear it"
	case strings.ContainsFunc(s, func(r rune) bool { return r <= 31 || r == 127 || r == 0x2028 || r == 0x2029 }):
		return "serverDescription is one line: a line break or a control character is not allowed"
	case utf8.RuneCountInString(s) > 200:
		return "serverDescription is at most 200 characters"
	}
	return ""
}

type Update struct {
	Create
	Present           map[string]bool
	PortMove          string
	ConfirmSharedPort bool
}

func Parse(body []byte) (Create, error)       { v, e := parseFields(body, false); return v.Create, e }
func ParseUpdate(body []byte) (Update, error) { return parseFields(body, true) }
func parseFields(body []byte, update bool) (Update, error) {
	var raw any
	c := new(validator)
	if err := json.Unmarshal(body, &raw); err != nil {
		c.add([]any{}, "invalid_format", "Invalid JSON", nil)
		return Update{}, &c.ValidationError
	}
	m, ok := raw.(map[string]any)
	if !ok {
		c.wrong([]any{}, "object", raw)
		return Update{}, &c.ValidationError
	}
	out := Update{Create: Create{Remark: "Default", Enabled: true, SecurityLayer: "default", ALPN: []string{}, DisableForFormats: []string{}}, Present: map[string]bool{}}
	fields := "bindingId profileId nodeId port remark priority enabled"
	if update {
		fields = "remark priority enabled port portMove confirmSharedPort"
	}
	for _, k := range strings.Fields(fields + " addressOverride portOverride sniOverride hostHeaderOverride pathOverride fingerprintOverride alpn allowInsecure securityLayer disableForFormats serverDescription isHidden") {
		v, has := m[k]
		if !has {
			continue
		}
		out.Present[k] = true
		p := []any{k}
		switch k {
		case "portMove":
			if x := c.enum(p, v, "host binding"); x != nil {
				out.PortMove = *x
			}
		case "confirmSharedPort":
			out.ConfirmSharedPort = c.boolean(p, v)
		case "bindingId":
			out.BindingID = c.uuid(p, v)
		case "profileId":
			out.ProfileID = c.uuid(p, v)
		case "nodeId":
			out.NodeID = c.uuid(p, v)
		case "port":
			out.Port = c.integer(p, v, 1, 65535)
		case "remark":
			if s := c.text(p, v, 1, 64); s != nil {
				out.Remark = *s
			}
		case "priority":
			if n := c.integer(p, v, 0, 1000); n != nil {
				out.Priority = *n
			}
		case "enabled":
			out.Enabled = c.boolean(p, v)
		case "allowInsecure":
			out.AllowInsecure = c.boolean(p, v)
		case "isHidden":
			out.IsHidden = c.boolean(p, v)
		case "addressOverride", "sniOverride", "hostHeaderOverride", "pathOverride":
			if v != nil {
				dst := map[string]**string{"addressOverride": &out.AddressOverride, "sniOverride": &out.SNIOverride, "hostHeaderOverride": &out.HostHeaderOverride, "pathOverride": &out.PathOverride}
				*dst[k] = c.text(p, v, 1, 253)
			}
		case "portOverride":
			if v != nil {
				out.PortOverride = c.integer(p, v, 1, 65535)
			}
		case "fingerprintOverride":
			if v != nil {
				out.FingerprintOverride = c.enum(p, v, "chrome firefox safari ios android edge random")
			}
		case "alpn":
			out.ALPN = c.array(k, v)
		case "securityLayer":
			if s := c.enum(p, v, "default tls none"); s != nil {
				out.SecurityLayer = *s
			}
		case "disableForFormats":
			out.DisableForFormats = c.array(k, v)
		case "serverDescription":
			if v != nil {
				out.ServerDescription = c.text(p, v, 0, 0)
				if s := out.ServerDescription; s != nil {
					if msg := description(*s); msg != "" {
						c.add(p, "custom", msg, nil)
					}
				}
			}
		}
	}
	if !update && !c.abort && (out.BindingID == nil || *out.BindingID == "") {
		for _, k := range []string{"profileId", "nodeId", "port"} {
			if _, ok := m[k]; !ok {
				c.add([]any{k}, "custom", k+" is required when bindingId is omitted", nil)
			}
		}
	}
	if len(c.Issues) > 0 {
		return Update{}, &c.ValidationError
	}
	return out, nil
}
