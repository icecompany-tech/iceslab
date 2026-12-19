package nodeinput

import (
	"math"
	"net/netip"
	"strconv"
	"strings"
)

func union(c *check, p []any, msg string, branches ...*check) {
	errs := make([][]Issue, len(branches))
	for i, b := range branches {
		errs[i] = b.Issues
	}
	c.add(p, "invalid_union", msg, object{"errors": errs})
}
func version(c *check, p []any, v any) any {
	a, b := new(check), new(check)
	root := []any{}
	str(1, 64, "")(a, root, v)
	if len(a.Issues) == 0 {
		return v
	}
	if s, ok := v.(string); ok {
		if versionRE.MatchString(s) {
			return v
		}
		pat := "/^[0-9a-f-]{36}@[0-9A-Za-z.+-]{1,64}$/i"
		b.add(root, "invalid_format", "Invalid string: must match pattern "+pat, object{"origin": "string", "format": "regex", "pattern": pat})
	} else {
		b.wrong(root, "string", v)
	}
	union(c, p, "Invalid input", a, b)
	return nil
}

const ipv4Pattern = `/^(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9][0-9]|[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9][0-9]|[0-9])$/`
const cidrv4Pattern = `/^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9][0-9]|[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9][0-9]|[0-9])\/([0-9]|[1-2][0-9]|3[0-2])$/`

func ipEntry(c *check, p []any, v any) any {
	s, ok := v.(string)
	root := []any{}
	if !ok {
		b := new(check)
		b.wrong(root, "string", v)
		union(c, p, "Must be an IP or CIDR", b, b, b, b)
		return nil
	}
	if a, e := netip.ParseAddr(s); e == nil && a.Zone() == "" {
		return s
	}
	if _, e := netip.ParsePrefix(s); e == nil {
		return s
	}
	var branches []*check
	for i, f := range []string{"ipv4", "ipv6", "cidrv4", "cidrv6"} {
		b := new(check)
		m := object{"format": f}
		if i == 0 {
			m["origin"] = "string"
			m["pattern"] = ipv4Pattern
		}
		if i == 2 {
			m["origin"] = "string"
			m["pattern"] = cidrv4Pattern
		}
		msg := []string{"Invalid IPv4 address", "Invalid IPv6 address", "Invalid IPv4 range", "Invalid IPv6 range"}[i]
		code := "invalid_format"
		if i == 3 {
			addr, prefix, _ := strings.Cut(s, "/")
			a, e := netip.ParseAddr(addr)
			n, err := strconv.ParseFloat(prefix, 64)
			if e == nil && a.Is6() && a.Zone() == "" && err == nil && ((prefix == "NaN") || (n >= 0 && n <= 128 && n != math.Trunc(n) && jsNumber(n) == prefix)) {
				code = "custom"
				m = nil
			}
		}
		b.add(root, code, msg, m)
		branches = append(branches, b)
	}
	union(c, p, "Must be an IP or CIDR", branches...)
	return nil
}
func jsNumber(n float64) string {
	if n >= 1e-6 {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return strings.Replace(strconv.FormatFloat(n, 'e', -1, 64), "e-0", "e-", 1)
}
