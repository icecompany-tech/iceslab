package render

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
)

// A preset's matcher kinds are alternatives. Xray ANDs unlike fields on a
// single rule, so emit a consecutive rule for each kind, in TS order.
type xrayPresetRule struct {
	match  frameField
	action string
}

func xrayPreset(rules []DeviceRouteRule) []xrayPresetRule {
	var out []xrayPresetRule
	for _, rule := range rules {
		var domains, ips, ports []string
		for _, m := range rule.Match {
			if port, ok := strings.CutPrefix(m, "port:"); ok {
				ports = append(ports, port)
				continue
			}
			bare, _, _ := strings.Cut(m, "/")
			if _, err := netip.ParseAddr(bare); err == nil || strings.HasPrefix(m, "geoip:") {
				ips = append(ips, m)
				continue
			}
			prefix, _, hasPrefix := strings.Cut(m, ":")
			if !hasPrefix || (prefix != "geosite" && prefix != "domain" && prefix != "full" && prefix != "keyword" && prefix != "regexp") {
				m = "domain:" + m
			}
			domains = append(domains, m)
		}
		if len(domains) > 0 {
			out = append(out, xrayPresetRule{frameField{"domain", domains}, rule.Action})
		}
		if len(ips) > 0 {
			out = append(out, xrayPresetRule{frameField{"ip", ips}, rule.Action})
		}
		if len(ports) > 0 {
			out = append(out, xrayPresetRule{frameField{"port", strings.Join(ports, ",")}, rule.Action})
		}
	}
	return out
}

func xrayRulesFor(preset []xrayPresetRule, proxy frameField) []any {
	var rules []any
	for _, rule := range preset {
		target := proxy
		switch rule.action {
		case "direct", "block":
			target = frameField{"outboundTag", rule.action}
		default:
			if target.key == "" {
				continue
			}
		}
		rules = append(rules, frameObject{{"type", "field"}, rule.match, target})
	}
	return rules
}

func xrayDomainRules(domains ConfigDomains, firstProxy string) []any {
	var rules []any
	for _, bucket := range []struct {
		names  []string
		target string
	}{
		{domains.Block, "block"}, {domains.Direct, "direct"}, {domains.Proxy, firstProxy},
	} {
		if len(bucket.names) > 0 && bucket.target != "" {
			rules = append(rules, frameObject{{"type", "field"}, {"domain", bucket.names}, {"outboundTag", bucket.target}})
		}
	}
	return rules
}

func xraySplitDNS(opts ConfigOptions) frameObject {
	if opts.OwnPresetRules != nil {
		return nil
	}
	var address string
	var domains []string
	switch opts.RoutingPreset {
	case "ru-split":
		address, domains = "77.88.8.8", []string{"geosite:category-ru", "geosite:category-gov-ru"}
	case "cn-split":
		address, domains = "223.5.5.5", []string{"geosite:cn"}
	default:
		return nil
	}
	return frameObject{{"servers", []any{frameObject{{"address", address}, {"domains", domains}, {"skipFallback", true}}, "8.8.8.8"}}}
}

// Source objects arrive in the database client's key order. Parsing preserves
// that order and JS number/string semantics through the frame writer.
func xrayCustomRules(raw []json.RawMessage) ([]any, error) {
	var rules []any
	for _, data := range raw {
		rule, err := parseFrameValue(string(data))
		if err != nil {
			return nil, errors.New("xray: invalid custom routing rule")
		}
		switch rule.(type) {
		case frameObject, []any:
			rules = append(rules, rule)
		default:
			return nil, nil // settings.service accepts only an array of non-null objects
		}
	}
	return rules, nil
}

type xrayConfigFrame struct {
	root    frameObject
	preset  []xrayPresetRule
	custom  []any
	domains ConfigDomains
	dns     frameObject
}

// The code Default for each Xray format, in templates.defaults.ts field order.
func defaultXray() frameObject {
	return frameObject{
		{"log", frameObject{{"loglevel", "warning"}}},
		{"inbounds", []any{frameObject{{"tag", "socks-in"}, {"port", 10808}, {"listen", "127.0.0.1"}, {"protocol", "socks"}, {"settings", frameObject{{"auth", "noauth"}, {"udp", true}}}}}},
		{"outbounds", []any{frameObject{{"tag", "direct"}, {"protocol", "freedom"}}, frameObject{{"tag", "block"}, {"protocol", "blackhole"}}}},
		{"routing", frameObject{}},
	}
}

var errXrayFrameMismatch = errors.New("xray template format mismatch")

func prepareXrayFrame(opts ConfigOptions, array bool) (xrayConfigFrame, error) {
	var root frameObject
	routing := true
	if opts.Frame != nil {
		want := "xrayjson"
		if array {
			want = "xrayjson-array"
		}
		if opts.Frame.format != want {
			return xrayConfigFrame{}, errXrayFrameMismatch
		}
		root, routing = opts.Frame.jsonRoot.without("iceslab"), opts.Frame.routing
	} else {
		root = defaultXray()
	}
	if array && opts.Frame == nil {
		torrent := frameObject{{"type", "field"}, {"protocol", []string{"bittorrent"}}, {"outboundTag", "direct"}}
		root.set("routing", frameObject{{"rules", []any{torrent}}})
	}
	f := xrayConfigFrame{root: root}
	if routing {
		rules, err := xrayCustomRules(opts.CustomRules)
		if err != nil {
			return xrayConfigFrame{}, err
		}
		f.custom, f.preset, f.dns, f.domains = rules, xrayPreset(opts.EffectiveRules()), xraySplitDNS(opts), opts.Domains
	}
	// insertAfter in the TS formatter copies into a fresh JS object when it
	// adds split DNS. Its __proto__ setter is not an enumerable JSON field.
	if _, hasDNS := root.get("dns"); !hasDNS && f.dns != nil {
		if value, exists := root.get("__proto__"); exists {
			proto, _ := value.(frameObject)
			for _, key := range []string{"outbounds", "routing"} {
				_, own := root.get(key)
				if _, inherited := proto.get(key); inherited && !own {
					return xrayConfigFrame{}, errors.New("xray template requires inherited configuration")
				}
			}
			f.root = root.without("__proto__")
		}
	}
	return f, nil
}

func xrayFillFrame(f xrayConfigFrame, root frameObject, head []any, fragment bool, firstProxy string, proxy frameField, balancer frameObject) frameObject {
	// DNS goes immediately after log (or first), only when no dns key exists.
	cfg := root.without()
	if _, hasDNS := cfg.get("dns"); !hasDNS && f.dns != nil {
		i := 0
		for pos, field := range cfg {
			if field.key == "log" {
				i = pos + 1
				break
			}
		}
		cfg = append(cfg, frameField{})
		copy(cfg[i+1:], cfg[i:])
		cfg[i] = frameField{"dns", f.dns}
	}
	ownOutbounds, _ := cfg.value("outbounds").([]any)
	outbounds := frameList{head, ownOutbounds}
	if fragment {
		outbounds = append(outbounds, []any{xrayFragment()})
	}
	cfg.set("outbounds", outbounds)

	route, _ := cfg.value("routing").(frameObject)
	preset := xrayRulesFor(f.preset, proxy)
	strategy := route.value("domainStrategy")
	if strategy == nil {
		if len(preset) > 0 {
			strategy = "IPIfNonMatch"
		} else {
			strategy = "AsIs"
		}
	}
	result := frameObject{{"domainStrategy", strategy}}
	ownBalancers, _ := route.value("balancers").([]any)
	if balancer != nil {
		result.set("balancers", frameList{[]any{balancer}, ownBalancers})
	} else if len(ownBalancers) > 0 {
		result.set("balancers", ownBalancers)
	}
	result = append(result, route.without("domainStrategy", "balancers", "rules")...)
	ownRules, _ := route.value("rules").([]any)
	if proxy.key == "" {
		proxy = frameField{"outboundTag", "direct"}
	}
	catch := frameObject{{"type", "field"}, {"network", "tcp,udp"}, proxy}
	result.set("rules", frameList{f.custom, xrayDomainRules(f.domains, firstProxy), preset, ownRules, []any{catch}})
	cfg.set("routing", result)
	return cfg
}
