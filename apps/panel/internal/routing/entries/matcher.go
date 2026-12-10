// Package entries classifies the matchers stored in routing policies and presets.
package entries

import (
	"net"
	"regexp"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/jsregexp"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

func policyIPFamily(s string, operator bool) int {
	address := s
	if before, after, found := strings.Cut(s, "%"); operator && found && strings.Contains(before, ":") && after != "" {
		address = before
	}
	if net.ParseIP(address) == nil {
		return 0
	}
	if strings.Contains(address, ":") {
		return 6
	}
	return 4
}

func isCidr(e string, operator bool) bool {
	cut := strings.Index(e, "/")
	if cut <= 0 {
		return false
	}
	family := policyIPFamily(e[:cut], operator)
	bits := e[cut+1:]
	if family == 0 || !regexp.MustCompile(`^\d{1,3}$`).MatchString(bits) {
		return false
	}
	n, _ := strconv.Atoi(bits)
	if family == 4 {
		return n <= 32
	}
	return n <= 128
}

// ECMAScript \S in domain:, full: and keyword: entries excludes these whitespace characters.
var policyWord = regexp.MustCompile(`^[^\t\n\v\f\r\p{Zs}\x{FEFF}\x{2028}\x{2029}]+$`)

// The operator validates the JavaScript syntax of stored patterns. The node
// renderer only emits expressions accepted by its Go regexp engine.
func classifyPolicyEntry(raw string, operator bool) string {
	e := names.Trim(raw)
	switch {
	case e == "":
		return ""
	case strings.HasPrefix(e, "geoip:") || strings.HasPrefix(e, "ext-ip:"):
		if ParseGeoRef(e, "ip") != nil {
			return "ip"
		}
		return ""
	case strings.HasPrefix(e, "geosite:") || strings.HasPrefix(e, "ext:") || strings.HasPrefix(e, "ext-domain:"):
		if ParseGeoRef(e, "domain") != nil {
			return "domain"
		}
		return ""
	}
	for _, p := range []string{"domain:", "full:", "keyword:"} {
		if rest, ok := strings.CutPrefix(e, p); ok {
			if policyWord.MatchString(rest) {
				return "domain"
			}
			return ""
		}
	}
	if rest, ok := strings.CutPrefix(e, "regexp:"); ok {
		// RE2, not JavaScript as the old code asked: xray and sing-box on the node
		// compile it with Go's regexp, and refuse the whole config over one entry
		// they cannot read (Бк-167, policy_test.go).
		if operator && rest != "" && jsregexp.Valid(rest) {
			return "domain"
		}
		if _, err := regexp.Compile(rest); !operator && err == nil && rest != "" {
			return "domain"
		}
		return ""
	}
	if policyIPFamily(e, operator) != 0 || isCidr(e, operator) {
		return "ip"
	}
	if regexp.MustCompile(`^[A-Za-z0-9_*]([A-Za-z0-9_*.-]*[A-Za-z0-9_])?$`).MatchString(e) {
		return "domain"
	}
	return ""
}

// OperatorPolicyEntry reports the kind accepted by the administrative write contract.
func OperatorPolicyEntry(raw string) string { return classifyPolicyEntry(raw, true) }

// NodePolicyEntry reports the kind the installed Go cores can render.
func NodePolicyEntry(raw string) string { return classifyPolicyEntry(raw, false) }

// GeoRef is a geo reference in a rule entry (geo-names.ts:47-58).
type GeoRef struct {
	Set, Tag, BaseTag, Field, Entry string
}

// ParseGeoRef is parseGeoRef: geosite:, geoip:, ext:<set>:<tag> and its ext-domain:
// and ext-ip: forms; nil for an entry that names no set.
func ParseGeoRef(entry, field string) *GeoRef {
	e := names.Trim(entry)
	var set, tag string
	switch {
	case strings.HasPrefix(e, "geosite:"):
		set, tag = "geosite", strings.TrimPrefix(e, "geosite:")
	case strings.HasPrefix(e, "geoip:"):
		set, tag = "geoip", strings.TrimPrefix(e, "geoip:")
	default:
		rest, ok := "", false
		for _, p := range []string{"ext:", "ext-domain:", "ext-ip:"} {
			if rest, ok = strings.CutPrefix(e, p); ok {
				break
			}
		}
		if !ok {
			return nil
		}
		parts := strings.Split(rest, ":")
		if len(parts) != 2 {
			return nil
		}
		set, tag = parts[0], parts[1]
	}
	base := names.Lower(strings.Split(strings.TrimPrefix(tag, "!"), "@")[0])
	if set == "" || base == "" {
		return nil
	}
	return &GeoRef{Set: set, Tag: tag, BaseTag: base, Field: field, Entry: e}
}
