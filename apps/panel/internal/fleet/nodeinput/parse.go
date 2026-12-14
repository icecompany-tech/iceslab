// Package nodeinput validates create-node JSON before authorization and persistence.
package nodeinput

import (
	"encoding/json"
	"fmt"
	"math"

	"regexp"

	"strconv"
	"strings"

	"unicode/utf8"
)

// MaxUsersLimit bounds the relative node weight used for distribution.
const MaxUsersLimit = 100_000
const Engines = "xray hysteria singbox amneziawg naive mieru mtproto"
const Protocols = "xray hysteria amneziawg naive shadowsocks mtproto mieru tuic anytls shadowtls"
const Components = "xray singbox hysteria amneziawg-module amneziawg-tools mtg mita caddy-naive"

type Create struct {
	// CoreVersionOrder preserves request order for catalog validation errors.
	CoreVersionOrder      []string                     `json:"-"`
	Name                  string                       `json:"name"`
	Address               string                       `json:"address"`
	Protocol              *string                      `json:"protocol,omitempty"`
	IntendedEngines       []string                     `json:"intendedEngines,omitempty"`
	CountryCode           *string                      `json:"countryCode,omitempty"`
	RegionID              *string                      `json:"regionId,omitempty"`
	ConsumptionMultiplier float64                      `json:"consumptionMultiplier"`
	MaxUsers              *int                         `json:"maxUsers,omitempty"`
	Domain                *string                      `json:"domain,omitempty"`
	Hardening             *Hardening                   `json:"hardening,omitempty"`
	SingboxEngine         *bool                        `json:"singboxEngine,omitempty"`
	DNS                   *DNS                         `json:"dns,omitempty"`
	CoreVersions          map[string]string            `json:"coreVersions,omitempty"`
	CoreRecipes           map[string]map[string]string `json:"coreRecipes,omitempty"`
}
type Hardening struct {
	UFWLockdown       *bool    `json:"ufwLockdown,omitempty"`
	Fail2Ban          *bool    `json:"fail2ban,omitempty"`
	RealisticFallback *bool    `json:"realisticFallback,omitempty"`
	SSHAllowlist      []string `json:"sshAllowlist,omitempty"`
}
type DNS struct {
	Servers       []Server `json:"servers"`
	QueryStrategy *string  `json:"queryStrategy,omitempty"`
	DisableCache  *bool    `json:"disableCache,omitempty"`
}
type Server struct {
	Address      string   `json:"address"`
	Domains      []string `json:"domains"`
	ExpectIPs    []string `json:"expectIps"`
	SkipFallback bool     `json:"skipFallback"`
}
type Issue struct {
	Path          []any
	Code, Message string
	Details       map[string]any
}

func (i Issue) MarshalJSON() ([]byte, error) {
	m := map[string]any{"path": i.Path, "code": i.Code, "message": i.Message}
	for k, v := range i.Details {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("marshal validation issue: %w", err)
	}
	return b, nil
}

type ValidationError struct{ Issues []Issue }

func (*ValidationError) Error() string { return "Invalid input" }

type check struct{ ValidationError }
type rule func(*check, []any, any) any
type object map[string]any
type absent struct{}

func child(p []any, k any) []any { return append(p[:len(p):len(p)], k) }
func (c *check) add(p []any, code, msg string, meta map[string]any) {
	c.Issues = append(c.Issues, Issue{p, code, msg, meta})
}
func (c *check) bad(p []any, code, msg string) { c.add(p, code, msg, nil) }
func (c *check) wrong(p []any, expected string, v any) {
	typ := "null"
	switch v.(type) {
	case absent:
		typ = "undefined"
	case *ordered:
		typ = "object"
	case []any:
		typ = "array"
	case string:
		typ = "string"
	case float64:
		typ = "number"
	case bool:
		typ = "boolean"
	}
	m := object{"expected": expected}
	if expected == "int" {
		m["format"] = "safeint"
	}
	c.add(p, "invalid_type", "Invalid input: expected "+expected+", received "+typ, m)
}
func quoted(s string) string { return "\"" + s + "\"" }
func field(p []any) string {
	if len(p) == 0 {
		return ""
	}
	s, _ := p[len(p)-1].(string)
	return s
}
func obj(fields map[string]rule, required string, strict bool) rule {
	return func(c *check, p []any, v any) any {
		m, ok := v.(*ordered)
		if !ok {
			typ := "object"
			if field(p) == "coreVersions" {
				typ = "record"
			}
			c.wrong(p, typ, v)
			return nil
		}
		out := object{}
		order := fieldOrder(field(p))
		if len(p) == 0 {
			order = fieldOrder("root")
		}
		if field(p) == "coreVersions" {
			order = m.keys
		}
		for _, k := range order {
			r, found := fields[k]
			if !found {
				continue
			}
			x, has := m.values[k]
			if !has {
				if !strings.Contains(" "+required+" ", " "+k+" ") {
					continue
				}
				x = absent{}
			}
			out[k] = r(c, child(p, k), x)
		}
		if strict {
			var extra []string
			for _, k := range m.keys {
				if _, ok := fields[k]; !ok {
					extra = append(extra, k)
				}
			}
			if len(extra) > 0 {
				q := make([]string, len(extra))
				for i, k := range extra {
					q[i] = quoted(k)
				}
				prefix := "Unrecognized keys: "
				if len(extra) == 1 {
					prefix = "Unrecognized key: "
				}
				c.add(p, "unrecognized_keys", prefix+strings.Join(q, ", "), object{"keys": extra})
			}
		}
		return out
	}
}

func fieldOrder(key string) []string {
	return map[string][]string{"root": strings.Fields("name address protocol intendedEngines countryCode consumptionMultiplier regionId maxUsers domain hardening singboxEngine dns coreVersions coreRecipes"), "hardening": strings.Fields("ufwLockdown fail2ban realisticFallback sshAllowlist"), "dns": strings.Fields("servers queryStrategy disableCache"), "": strings.Fields("address domains expectIps skipFallback"), "coreRecipes": strings.Fields("naive amneziawg tproxy-server"), "naive": strings.Fields("engine caddy xcaddy forwardproxy"), "amneziawg": strings.Fields("engine moduleTag moduleCommit toolsTag toolsCommit"), "tproxy-server": strings.Fields("engine commit")}[key]
}

func nullable(r rule) rule {
	return func(c *check, p []any, v any) any {
		if v == nil {
			return nil
		}
		return r(c, p, v)
	}
}
func (c *check) bound(p []any, origin string, n int, small, exact, inclusive bool, msg string) {
	code, side, key, op := "too_big", "big", "maximum", "<"
	if small {
		code, side, key, op = "too_small", "small", "minimum", ">"
	}
	if inclusive {
		op += "="
	}
	m := object{"origin": origin, key: n, "inclusive": inclusive}
	if exact {
		m["exact"] = true
		op = "exactly "
	}
	if msg == "" {
		verb, unit := "to be ", ""
		switch origin {
		case "string":
			verb, unit = "to have ", " characters"
		case "array":
			verb, unit = "to have ", " items"
		}
		msg = fmt.Sprintf("Too %s: expected %s %s%s%d%s", side, origin, verb, op, n, unit)
	}
	if origin == "int" {
		m["note"] = "Integers must be within the safe integer range."
	}
	c.add(p, code, msg, m)
}
func str(min, max int, pattern string) rule {
	var re *regexp.Regexp
	if pattern != "" {
		re = regexp.MustCompile(pattern)
	}
	return func(c *check, p []any, v any) any {
		s, ok := v.(string)
		if !ok {
			c.wrong(p, "string", v)
			return nil
		}
		n := utf8.RuneCountInString(s)
		f := field(p)
		msgs := map[string][3]string{"name": {"Name is required", "Name too long", "Name may contain letters, digits, dot, underscore, hyphen"}, "domain": {"", "", "Domain must be a bare FQDN (no scheme, no port)"}}
		if len(p) == 1 && f == "address" {
			msgs[f] = [3]string{"Address is required", "Address too long", "Address must be host or host:port (IPv4 or DNS, no scheme)"}
		}
		m := msgs[f]
		if n < min {
			c.bound(p, "string", min, true, f == "countryCode", true, m[0])
		}
		if max > 0 && n > max {
			c.bound(p, "string", max, false, f == "countryCode", true, m[1])
		}
		if re != nil && !re.MatchString(s) {
			pat := "/" + pattern + "/"
			format := "regex"
			msg := m[2]
			if f == "regionId" {
				pat = uuidPattern
				format = "uuid"
				msg = "Invalid UUID"
			}
			if msg == "" {
				msg = "Invalid string: must match pattern " + pat
			}
			c.add(p, "invalid_format", msg, object{"origin": "string", "format": format, "pattern": pat})
		}
		return s
	}
}

const uuidPattern = "/^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$/"

func one(options string) rule {
	a := strings.Fields(options)
	qs := make([]string, len(a))
	for i, s := range a {
		qs[i] = quoted(s)
	}
	msg := "Invalid option: expected one of " + strings.Join(qs, "|")
	if len(a) == 1 {
		msg = "Invalid input: expected " + qs[0]
	}
	return func(c *check, p []any, v any) any {
		for _, x := range a {
			if v == x {
				return x
			}
		}
		c.add(p, "invalid_value", msg, object{"values": a})
		return nil
	}
}
func boolean(c *check, p []any, v any) any {
	if _, ok := v.(bool); !ok {
		c.wrong(p, "boolean", v)
	}
	return v
}
func list(r rule, min, max int) rule {
	return func(c *check, p []any, v any) any {
		a, ok := v.([]any)
		if !ok {
			c.wrong(p, "array", v)
			return nil
		}
		if len(a) < min {
			c.bound(p, "array", min, true, false, true, "")
			return nil
		}
		if len(a) > max {
			c.bound(p, "array", max, false, false, true, "")
			return nil
		}
		for i, x := range a {
			a[i] = r(c, child(p, i), x)
		}
		return a
	}
}
func refine(r rule, pred func(any) bool, msg string) rule {
	return func(c *check, p []any, v any) any {
		n := len(c.Issues)
		out := r(c, p, v)
		if out == nil {
			return nil
		}
		for _, i := range c.Issues[n:] {
			switch i.Code {
			case "invalid_type", "unrecognized_keys", "invalid_value", "invalid_union":
				return out
			}
		}
		if !pred(out) {
			c.bad(p, "custom", msg)
		}
		return out
	}
}
func number(max int, whole bool) rule {
	return func(c *check, p []any, v any) any {
		n, ok := v.(float64)
		if !ok {
			c.wrong(p, "number", v)
			return nil
		}
		if whole {
			if n != math.Trunc(n) {
				c.wrong(p, "int", n)
				return nil
			}
			const safe = 9007199254740991
			if math.Abs(n) > safe {
				lim := int64(safe)
				if n < 0 {
					lim = -lim
				}
				c.bound(p, "int", int(lim), n < 0, false, true, "")
			}
			if n <= 0 {
				c.bound(p, "number", 0, true, false, false, "")
			}
		} else if n < 0 {
			c.bound(p, "number", 0, true, false, true, "")
		}
		if n > float64(max) {
			c.bound(p, "number", max, false, false, true, "")
		}
		if !whole && math.Abs(n*10-math.Round(n*10)) >= 1e-9 {
			c.bad(p, "custom", "the multiplier goes in steps of 0.1")
		}
		return n
	}
}

const CatalogVersionPattern = "^[0-9a-fA-F-]{36}@[0-9a-zA-Z.+-]{1,64}$"

var versionRE = regexp.MustCompile(CatalogVersionPattern)

func ValidVersion(value string) bool {
	n := utf8.RuneCountInString(value)
	return (n >= 1 && n <= 64) || versionRE.MatchString(value)
}

func dnsRule() rule {
	server := obj(map[string]rule{"address": str(1, 253, ""), "domains": list(str(1, 253, ""), 0, 64), "expectIps": list(str(1, 64, ""), 0, 32), "skipFallback": boolean}, "address", false)
	return obj(map[string]rule{"servers": list(server, 1, 16), "queryStrategy": one("UseIP UseIPv4 UseIPv6"), "disableCache": boolean}, "servers", false)
}

func rules() rule {
	addr := refine(str(3, 255, "^[a-zA-Z0-9.-]+(:\\d{1,5})?$"), func(v any) bool {
		_, port, has := strings.Cut(v.(string), ":")
		if !has {
			return true
		}
		port, _, _ = strings.Cut(port, ":")
		port = strings.TrimSpace(port)
		n, err := strconv.ParseFloat(port, 64)
		if err != nil && len(port) > 2 && port[0] == '0' && strings.ContainsRune("xXbBoO", rune(port[1])) {
			u, e := strconv.ParseUint(port, 0, 64)
			if e == nil {
				n = float64(u)
			}
		}
		return n >= 1 && n <= 65535
	}, "Address port must be between 1 and 65535")
	hard := obj(map[string]rule{"ufwLockdown": boolean, "fail2ban": boolean, "realisticFallback": boolean, "sshAllowlist": list(ipEntry, 0, 16)}, "", true)
	eng := refine(list(one(Engines), 0, 7), func(v any) bool {
		seen := map[string]bool{}
		for _, x := range v.([]any) {
			s := x.(string)
			if seen[s] {
				return false
			}
			seen[s] = true
		}
		return true
	}, "an engine is listed twice")
	versions := map[string]rule{}
	for _, k := range strings.Fields(Components) {
		versions[k] = version
	}
	return obj(map[string]rule{"name": str(1, 64, "^[a-zA-Z0-9._-]+$"), "address": addr, "protocol": one(Protocols), "intendedEngines": eng, "singboxEngine": boolean, "countryCode": nullable(str(2, 2, "^[A-Z]{2}$")), "regionId": nullable(str(0, 0, "^(?:00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff|(?i:[a-f0-9]{8}-[a-f0-9]{4}-[1-8][a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}))$")), "maxUsers": nullable(number(MaxUsersLimit, true)), "consumptionMultiplier": number(100, false), "domain": nullable(str(0, 255, "^[a-zA-Z0-9.-]+$")), "dns": nullable(dnsRule()), "hardening": nullable(hard), "coreVersions": obj(versions, "", true), "coreRecipes": recipes()}, "name address", false)
}

func Parse(body []byte) (Create, error) {
	c := new(check)
	raw, parseErr := readBody(body)
	if parseErr != nil {
		c.bad([]any{}, "invalid_format", "Invalid JSON")
		return Create{}, &c.ValidationError
	}
	out := rules()(c, []any{}, raw)
	if len(c.Issues) > 0 {
		return Create{}, &c.ValidationError
	}
	b, err := json.Marshal(out)
	if err != nil {
		return Create{}, fmt.Errorf("node input: %w", err)
	}
	v := Create{ConsumptionMultiplier: 1}
	if err = json.Unmarshal(b, &v); err != nil {
		return Create{}, fmt.Errorf("node input: %w", err)
	}
	if versions, ok := raw.(*ordered).values["coreVersions"].(*ordered); ok {
		v.CoreVersionOrder = versions.keys
	}
	normalizeDNS(v.DNS)
	return v, nil
}

func normalizeDNS(dns *DNS) {
	if dns != nil {
		for i := range dns.Servers {
			s := &dns.Servers[i]
			if s.Domains == nil {
				s.Domains = []string{}
			}
			if s.ExpectIPs == nil {
				s.ExpectIPs = []string{}
			}
		}
	}
}

// ParseDNS applies the same defaults and field filtering as node creation.
// The dedicated DNS editor performs extra checks on resolver addresses.
func ParseDNS(data []byte) (*DNS, error) {
	raw, err := readBody(data)
	if err != nil {
		return nil, fmt.Errorf("decode dns: %w", err)
	}
	c := new(check)
	value := nullable(dnsRule())(c, []any{"dns"}, raw)
	if len(c.Issues) != 0 {
		return nil, &c.ValidationError
	}
	clean, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal dns: %w", err)
	}
	var dns *DNS
	if err := json.Unmarshal(clean, &dns); err != nil {
		return nil, fmt.Errorf("decode normalized dns: %w", err)
	}
	normalizeDNS(dns)
	return dns, nil
}
