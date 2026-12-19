package nodepolicies

import (
	"fmt"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type editCheck struct {
	httpjson.Check
	fatal int
}

func pathAt(p []any, k any) []any { return append(slices.Clone(p), k) }
func field(o map[string]any, k string) any {
	if v, ok := o[k]; ok {
		return v
	}
	return httpjson.AbsentBody{}
}
func (c *editCheck) badType(k string, p []any, v any) {
	c.fatal++
	c.Issue(httpjson.BodyTypeIssue(k, p, v))
}
func (c *editCheck) obj(v any, p []any) map[string]any {
	o, ok := v.(map[string]any)
	if !ok {
		c.badType("object", p, v)
	}
	return o
}
func (c *editCheck) big(k string, p []any, n int, msg string) {
	if msg == "" {
		unit := "characters"
		if k == "array" {
			unit = "items"
		}
		msg = fmt.Sprintf("Too big: expected %s to have <=%d %s", k, n, unit)
	}
	c.Issue(map[string]any{"origin": k, "code": "too_big", "maximum": n, "inclusive": true, "path": p, "message": msg})
}
func (c *editCheck) text(v any, p []any, minLen, maxLen int, small, big string) *string {
	s, ok := v.(string)
	if !ok {
		c.badType("string", p, v)
		return nil
	}
	l := utf8.RuneCountInString(s)
	if l < minLen {
		if small == "" {
			small = fmt.Sprintf("Too small: expected string to have >=%d characters", minLen)
		}
		c.Issue(map[string]any{"origin": "string", "code": "too_small", "minimum": minLen, "inclusive": true, "path": p, "message": small})
	}
	if l > maxLen {
		c.big("string", p, maxLen, big)
	}
	return &s
}
func (c *editCheck) enum(v any, p []any, vs ...string) string {
	s, _ := v.(string)
	if slices.Contains(vs, s) {
		return s
	}
	c.fatal++
	c.Issue(map[string]any{"code": "invalid_value", "values": vs, "path": p, "message": "Invalid option: expected one of \"" + strings.Join(vs, "\"|\"") + "\""})
	return ""
}
func (c *editCheck) list(v any, p []any, maxItems, maxLen int) []string {
	arr, ok := v.([]any)
	if !ok {
		c.badType("array", p, v)
		return nil
	}
	values := make([]string, len(arr))
	for i, v := range arr {
		if s := c.text(v, pathAt(p, i), 1, maxLen, "", ""); s != nil {
			values[i] = *s
		}
	}
	if len(arr) > maxItems {
		c.big("array", p, maxItems, "")
	}
	return values
}
func (c *editCheck) uuid(v any, p []any) *uuid.UUID {
	s, ok := v.(string)
	if !ok {
		c.badType("string", p, v)
		return nil
	}
	id, ref := httpjson.ParseUUID("id", s)
	if ref != nil {
		issue := ref.Fields["issues"].([]any)[0].(map[string]any)
		issue["path"] = p
		c.Issue(issue)
		return nil
	}
	return &id
}
func validPorts(s string) bool {
	read := func(v string) int {
		if len(v) == 0 || len(v) > 5 {
			return -1
		}
		for i := range len(v) {
			if v[i] < '0' || v[i] > '9' {
				return -1
			}
		}
		n, _ := strconv.Atoi(v)
		return n
	}
	for p := range strings.SplitSeq(s, ",") {
		lo, hi, has := strings.Cut(strings.TrimSpace(p), "-")
		a := read(lo)
		b := a
		if has {
			b = read(hi)
		}
		if a < 1 || b > 65535 || b < a {
			return false
		}
	}
	return true
}
func (c *editCheck) custom(p []any, msg string) {
	c.Issue(map[string]any{"code": "custom", "path": p, "message": msg})
}
func (c *editCheck) rule(o map[string]any, p []any, dirs map[uuid.UUID]string) Rule {
	base := c.fatal
	r := Rule{Enabled: true}
	if v, ok := o["id"]; ok {
		_ = c.uuid(v, pathAt(p, "id"))
	} // The old service generates new IDs for every replacement.
	if v, ok := o["enabled"]; ok {
		var good bool
		r.Enabled, good = v.(bool)
		if !good {
			c.badType("boolean", pathAt(p, "enabled"), v)
		}
	}
	pm := pathAt(p, "match")
	if v, ok := o["match"]; ok {
		if m := c.obj(v, pm); m != nil {
			if x, ok := m["domain"]; ok {
				r.Match.Domain = c.list(x, pathAt(pm, "domain"), 200, 253)
			}
			if x, ok := m["ip"]; ok {
				r.Match.IP = c.list(x, pathAt(pm, "ip"), 200, 253)
			}
			if x := m["port"]; x != nil {
				r.Match.Port = c.text(x, pathAt(pm, "port"), 0, 64, "", "")
			}
			if x, ok := m["protocol"]; ok {
				r.Match.Protocol = c.list(x, pathAt(pm, "protocol"), 16, 32)
			}
			if x := m["network"]; x != nil {
				s := c.enum(x, pathAt(pm, "network"), "tcp", "udp", "tcp,udp")
				r.Match.Network = &s
			}
		}
	}
	pa := pathAt(p, "action")
	var direction bool
	if a := c.obj(field(o, "action"), pa); a != nil {
		r.Action.Kind = c.enum(field(a, "kind"), pathAt(pa, "kind"), "direct", "block", "warp", "cascade")
		if x := a["directionId"]; x != nil {
			raw, _ := x.(string)
			direction = raw != ""
			r.Action.DirectionID = c.uuid(x, pathAt(pa, "directionId"))
			if r.Action.DirectionID != nil {
				dirs[*r.Action.DirectionID] = raw
			}
		}
	}
	if base != c.fatal {
		return r
	}
	for _, spec := range []struct {
		k      string
		values []string
	}{{"domain", r.Match.Domain}, {"ip", r.Match.IP}} {
		for i, v := range spec.values {
			kind := routing.OperatorPolicyEntry(v)
			if kind == spec.k {
				continue
			}
			msg := "is not a domain matcher (geosite:, ext:, domain:, full:, keyword:, regexp:, or a hostname)"
			if spec.k == "ip" {
				msg = "is not an address matcher (geoip:, ext-ip:, an IP address or a CIDR)"
			}
			if kind == "ip" {
				msg = "is an address, it goes in the address list, not the domains"
			}
			if kind == "domain" {
				msg = "is a domain, it goes in the domain list, not the addresses"
			}
			c.custom(pathAt(pathAt(pm, spec.k), i), "\""+v+"\" "+msg)
		}
	}
	if r.Match.Port != nil && *r.Match.Port != "" && !validPorts(*r.Match.Port) {
		c.custom(pathAt(pm, "port"), "\""+*r.Match.Port+"\" is not a port list: ports 1-65535 and ranges like 1000-2000, comma-separated")
	}
	for i, v := range r.Match.Protocol {
		if !slices.Contains([]string{"http", "tls", "quic", "bittorrent"}, v) {
			c.custom(pathAt(pathAt(pm, "protocol"), i), "\""+v+"\" is not a protocol both engines match (http, tls, quic, bittorrent)")
		}
	}
	if r.Action.Kind == "cascade" && !direction {
		c.custom(pathAt(pa, "directionId"), "a cascade rule must name the direction it goes out through")
	}
	if r.Action.Kind != "cascade" && direction {
		c.custom(pathAt(pa, "directionId"), "a "+r.Action.Kind+" rule cannot carry a cascade direction")
	}
	return r
}
func parsePolicy(v any, create bool) (edit, *kernel.Refusal) {
	c := editCheck{}
	in := edit{directions: map[uuid.UUID]string{}}
	if o := c.obj(v, []any{}); o != nil {
		if _, present := o["name"]; present || create {
			in.name = c.text(field(o, "name"), []any{"name"}, 1, 64, "Name is required", "Name too long")
		}
		if x, present := o["description"]; present {
			in.describe = true
			if x != nil {
				in.description = c.text(x, []any{"description"}, 0, 500, "", "")
			}
		}
		if x, present := o["rules"]; present {
			p := []any{"rules"}
			arr, ok := x.([]any)
			if !ok {
				c.badType("array", p, x)
			} else {
				rules := make([]Rule, 0, len(arr))
				for i, x := range arr {
					pp := pathAt(p, i)
					if obj := c.obj(x, pp); obj != nil {
						rules = append(rules, c.rule(obj, pp, in.directions))
					}
				}
				if len(arr) > 200 {
					c.big("array", p, 200, "")
				}
				in.rules = &rules
			}
		}
	}
	return in, c.Refusal()
}
