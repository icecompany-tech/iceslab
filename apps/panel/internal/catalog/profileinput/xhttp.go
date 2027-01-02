package profileinput

import (
	"fmt"
	"strings"
)

// XHTTPIssue checks a profile or the effective binding without modifying
// stored settings. A null clears the override and lets the agent supply its
// default. The error points to the setting, never to its (untrusted) value.
func XHTTPIssue(protocol string, cfg, overrides map[string]any) Issue {
	if protocol != "xray" {
		return nil
	}
	get := func(key string) (any, string) {
		if v, ok := overrides[key]; ok {
			return v, "overrides"
		}
		return cfg[key], "config"
	}
	raw, _ := get("network")
	network, _ := raw.(string)
	if !strings.EqualFold(network, "xhttp") && !strings.EqualFold(network, "splithttp") {
		return nil
	}
	for _, option := range []struct {
		name string
		want float64
	}{
		{"tcpUserTimeout", 120000},
		{"tcpKeepAliveIdle", 120},
		{"tcpKeepAliveInterval", 30},
	} {
		value, source := get(option.name)
		if value != nil && value != option.want {
			return Issue{
				"code": "custom", "path": []any{source, option.name},
				"message": fmt.Sprintf("XHTTP requires %s to be %.0f", option.name, option.want),
			}
		}
	}
	return nil
}
