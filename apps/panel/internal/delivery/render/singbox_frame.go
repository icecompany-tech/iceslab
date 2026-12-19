package render

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
)

// fillSingboxFrame follows fillSingboxFrame in formats/singbox.ts. Only the
// owning objects are copied: nested operator settings are read-only.
func fillSingboxFrame(frame *ConfigFrame, peers []any, tags []string, deviceRules []DeviceRouteRule) (string, error) {
	if frame.format != "singbox" {
		return "", errors.New("sing-box template format mismatch")
	}
	cfg := frame.jsonRoot.without("iceslab")
	own, _ := cfg.value("outbounds").([]any)
	groupTags := make([]any, len(tags))
	for i, tag := range tags {
		groupTags[i] = tag
	}
	gone := make(map[string]bool)
	groups := make([]any, 0, len(own))
	for _, item := range own {
		group, _ := item.(frameObject)
		kind, err := frameJSString(group.get("type"))
		if err != nil {
			return "", err
		}
		if kind != "selector" && kind != "urltest" {
			groups = append(groups, group)
			continue
		}
		if len(tags) == 0 {
			tag, err := frameJSString(group.get("tag"))
			if err != nil {
				return "", err
			}
			gone[tag] = true
			continue
		}
		group = group.without()
		members, _ := group.value("outbounds").([]any)
		group.set("outbounds", frameList{groupTags, members})
		if _, exists := group.get("default"); group.value("type") == "selector" && !exists {
			group.set("default", tags[0])
		}
		groups = append(groups, group)
	}
	cfg.set("outbounds", frameList{peers, groups})

	value, hasRoute := cfg.get("route")
	route, _ := value.(frameObject)
	route = route.without()
	final, isString := route.value("final").(string)
	if isString && gone[final] {
		final = "direct"
		route.set("final", final)
	}
	ownRules, _ := route.value("rules").([]any)
	var rules, sets []any
	if frame.routing {
		target := ""
		if len(tags) > 0 {
			target = final
		}
		presetRules, presetSets := singboxDeviceRoute(deviceRules, target)
		for _, rule := range presetRules {
			rules = append(rules, rule)
		}
		for _, set := range presetSets {
			sets = append(sets, set)
		}
	}
	for _, item := range ownRules {
		rule, _ := item.(frameObject)
		if outbound, ok := rule.value("outbound").(string); ok && gone[outbound] {
			rule = rule.without()
			rule.set("outbound", "direct")
		}
		rules = append(rules, rule)
	}
	if hasRoute || len(rules) > 0 {
		var result frameObject
		if len(rules) > 0 {
			result = append(result, frameField{"rules", rules})
			ownSets, _ := route.value("rule_set").([]any)
			if len(sets)+len(ownSets) > 0 {
				result = append(result, frameField{"rule_set", frameList{sets, ownSets}})
			}
		}
		result = append(result, route.without("rules", "rule_set")...)
		cfg.set("route", result)
	}
	return encodeFrameObject(cfg)
}

// The TS builder uses String(o.type) and String(o.tag) even for unusual
// saved members, then uses strict equality for the selector's default.
func frameJSString(value any, present bool) (string, error) {
	if !present {
		return "undefined", nil
	}
	switch v := value.(type) {
	case string:
		return v, nil
	case nil:
		return "null", nil
	case bool:
		return strconv.FormatBool(v), nil
	case float64:
		if v == 0 {
			return "0", nil
		}
		if math.IsInf(v, 1) {
			return "Infinity", nil
		}
		if math.IsInf(v, -1) {
			return "-Infinity", nil
		}
		s, err := json.Marshal(v)
		return string(s), err
	case []any:
		items := make([]string, len(v))
		for i, item := range v {
			if item != nil {
				s, err := frameJSString(item, true)
				if err != nil {
					return "", err
				}
				items[i] = s
			}
		}
		return strings.Join(items, ","), nil
	case frameObject:
		if _, shadows := v.get("toString"); !shadows {
			return "[object Object]", nil
		}
	}
	return "", errors.New("invalid sing-box outbound type or tag")
}
