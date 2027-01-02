package render

import (
	"net/netip"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

type singboxRoute struct {
	Rules      []singboxRule    `json:"rules,omitempty"`
	RuleSets   []singboxRuleSet `json:"rule_set,omitempty"`
	Final      string           `json:"final"`
	AutoDetect bool             `json:"auto_detect_interface"`
}

type singboxRuleSet struct {
	Type   string `json:"type"`
	Tag    string `json:"tag"`
	Format string `json:"format"`
	URL    string `json:"url"`
}

type singboxRule struct {
	Private  bool     `json:"ip_is_private,omitempty"`
	RuleSets []string `json:"rule_set,omitempty"`
	Domain   []string `json:"domain,omitempty"`
	Suffix   []string `json:"domain_suffix,omitempty"`
	Keyword  []string `json:"domain_keyword,omitempty"`
	Regex    []string `json:"domain_regex,omitempty"`
	CIDR     []string `json:"ip_cidr,omitempty"`
	Ports    []int    `json:"port,omitempty"`
	Ranges   []string `json:"port_range,omitempty"`
	Action   string   `json:"action"`
	Outbound string   `json:"outbound,omitempty"`
}

type singboxRouting struct {
	rules    []singboxRule
	sets     []singboxRuleSet
	seenSets map[string]bool
}

// singboxDeviceRoute groups only adjacent rules with the same action. Different
// matcher kinds become consecutive rules so the client keeps their OR semantics.
func singboxDeviceRoute(rules []DeviceRouteRule, proxy string) ([]singboxRule, []singboxRuleSet) {
	routing := singboxRouting{seenSets: make(map[string]bool)}
	for len(rules) > 0 {
		n := 1
		for n < len(rules) && rules[n].Action == rules[0].Action {
			n++
		}
		routing.addGroup(rules[:n], proxy)
		rules = rules[n:]
	}
	return routing.rules, routing.sets
}

func (r *singboxRouting) addGroup(group []DeviceRouteRule, proxy string) {
	action, outbound := "route", proxy
	switch group[0].Action {
	case "block":
		action, outbound = "reject", ""
	case "direct":
		outbound = "direct"
	default:
		if proxy == "" {
			return
		}
	}
	var private bool
	var geo []string
	var domains singboxRule
	var cidr, ranges []string
	var ports []int
	seen := make(map[string]bool)
	for _, rule := range group {
		for _, m := range rule.Match {
			prefix, value, _ := strings.Cut(m, ":")
			switch {
			case m == "geoip:private":
				private = true
			case strings.HasPrefix(m, "geosite:"), strings.HasPrefix(m, "geoip:"):
				tag := prefix + "-" + names.Lower(value)
				if !seen[tag] {
					geo = append(geo, tag)
					seen[tag] = true
				}
				if !r.seenSets[tag] {
					url := "https://raw.githubusercontent.com/SagerNet/sing-" + prefix + "/rule-set/" + tag + ".srs"
					r.sets = append(r.sets, singboxRuleSet{"remote", tag, "binary", url})
					r.seenSets[tag] = true
				}
			case strings.HasPrefix(m, "full:"):
				domains.Domain = append(domains.Domain, value)
			case strings.HasPrefix(m, "domain:"):
				domains.Suffix = append(domains.Suffix, value)
			case strings.HasPrefix(m, "keyword:"):
				domains.Keyword = append(domains.Keyword, value)
			case strings.HasPrefix(m, "regexp:"):
				domains.Regex = append(domains.Regex, value)
			case strings.HasPrefix(m, "port:"):
				lo, hi, isRange := strings.Cut(value, "-")
				if isRange {
					ranges = append(ranges, lo+":"+hi)
				} else if port, err := strconv.Atoi(lo); err == nil {
					ports = append(ports, port)
				}
			default:
				addr, _, hasMask := strings.Cut(m, "/")
				ip, err := netip.ParseAddr(addr)
				if err != nil {
					domains.Suffix = append(domains.Suffix, m)
					continue
				}
				if !hasMask {
					m += "/" + strconv.Itoa(ip.BitLen())
				}
				cidr = append(cidr, m)
			}
		}
	}
	add := func(rule singboxRule) {
		rule.Action, rule.Outbound = action, outbound
		r.rules = append(r.rules, rule)
	}
	if private {
		add(singboxRule{Private: true})
	}
	if len(geo) != 0 {
		add(singboxRule{RuleSets: geo})
	}
	if len(domains.Domain)+len(domains.Suffix)+len(domains.Keyword)+len(domains.Regex) != 0 {
		add(domains)
	}
	if len(cidr) != 0 {
		add(singboxRule{CIDR: cidr})
	}
	if len(ports) != 0 {
		add(singboxRule{Ports: ports})
	}
	if len(ranges) != 0 {
		add(singboxRule{Ranges: ranges})
	}
}
