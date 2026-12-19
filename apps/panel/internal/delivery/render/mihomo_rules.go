package render

import (
	"iter"
	"net/netip"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

func mihomoGeoLines() []string {
	const base = "https://testingcf.jsdelivr.net/gh/MetaCubeX/meta-rules-dat@release/"
	return []string{"geo-auto-update: true", "geo-update-interval: 72", "geox-url:",
		"  geosite: \"" + base + "geosite.dat\"", "  geoip: \"" + base + "geoip.dat\"", "  mmdb: \"" + base + "country.mmdb\"", ""}
}

func mihomoDNS(opts ConfigOptions) []string {
	var lines []string
	first, second := "1.1.1.1", "8.8.8.8"
	var policies []string
	// An explicitly selected own preset, even one with zero rules, uses the generic resolver.
	if opts.OwnPresetRules == nil {
		switch opts.RoutingPreset {
		case "ru-split":
			first, second = "77.88.8.8", "1.1.1.1"
			policies = []string{`    "geosite:category-ru": 77.88.8.8`, `    "geosite:category-gov-ru": 77.88.8.8`}
		case "cn-split":
			first, second = "223.5.5.5", "1.1.1.1"
			policies = []string{`    "geosite:cn": 223.5.5.5`}
		}
	}
	lines = append(lines, "dns:", "  enable: true", "  enhanced-mode: fake-ip", "  fake-ip-range: 198.18.0.1/16",
		"  fake-ip-filter:", `    - "*.lan"`, `    - "+.local"`,
		"  default-nameserver:", "    - "+first, "    - "+second,
		"  proxy-server-nameserver:", "    - "+first, "    - "+second,
		"  nameserver:", "    - https://1.1.1.1/dns-query", "    - https://dns.google/dns-query")
	if len(policies) != 0 {
		lines = append(lines, "  nameserver-policy:")
		lines = append(lines, policies...)
	}
	return append(lines, "")
}

func mihomoNeedsGeo(rules []DeviceRouteRule) bool {
	for _, r := range rules {
		for _, m := range r.Match {
			if m != "geoip:private" && (strings.HasPrefix(m, "geoip:") || strings.HasPrefix(m, "geosite:")) {
				return true
			}
		}
	}
	return false
}

func mihomoRules(domains ConfigDomains, rules []DeviceRouteRule, proxy string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, group := range []struct {
			members []string
			target  string
		}{{domains.Block, "REJECT"}, {domains.Direct, "DIRECT"}, {domains.Proxy, proxy}} {
			if group.target == "" {
				continue
			}
			for _, m := range group.members {
				prefix, value, hasPrefix := strings.Cut(m, ":")
				switch prefix {
				case "domain", "full", "regexp", "keyword":
					// Exactly one prefix followed by a colon is stripped.
					if hasPrefix {
						m = value
					}
				}
				if !yield("  - DOMAIN-SUFFIX," + m + "," + group.target) {
					return
				}
			}
		}
		for _, r := range rules {
			target := proxy
			switch r.Action {
			case "direct":
				target = "DIRECT"
			case "block":
				target = "REJECT"
			}
			if target == "" {
				continue
			}
			for _, matcher := range r.Match {
				for _, line := range appendMihomoMatcher(nil, matcher, target) {
					if !yield(line) {
						return
					}
				}
			}
		}
	}
}

func appendMihomoMatcher(out []string, matcher, target string) []string {
	if matcher == "geoip:private" {
		for _, cidr := range []string{"IP-CIDR,10.0.0.0/8", "IP-CIDR,172.16.0.0/12", "IP-CIDR,192.168.0.0/16",
			"IP-CIDR,127.0.0.0/8", "IP-CIDR,169.254.0.0/16", "IP-CIDR6,fc00::/7", "IP-CIDR6,fe80::/10", "IP-CIDR6,::1/128"} {
			out = append(out, "  - "+cidr+","+target+",no-resolve")
		}
		return out
	}
	prefix, value, hasPrefix := strings.Cut(matcher, ":")
	if hasPrefix {
		var kind string
		switch prefix {
		case "geosite":
			kind = "GEOSITE"
		case "geoip":
			kind, value = "GEOIP", cases.Upper(language.Und).String(value)
		case "domain":
			kind = "DOMAIN-SUFFIX"
		case "full":
			kind = "DOMAIN"
		case "keyword":
			kind = "DOMAIN-KEYWORD"
		case "regexp":
			kind = "DOMAIN-REGEX"
		case "port":
			kind = "DST-PORT"
		}
		if kind != "" {
			return append(out, "  - "+kind+","+value+","+target)
		}
	}
	address, _, hasBits := strings.Cut(matcher, "/")
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return append(out, "  - DOMAIN-SUFFIX,"+matcher+","+target)
	}
	kind, mask := "IP-CIDR6", "/128"
	if ip.Is4() {
		kind, mask = "IP-CIDR", "/32"
	}
	if !hasBits {
		matcher += mask
	}
	return append(out, "  - "+kind+","+matcher+","+target+",no-resolve")
}
