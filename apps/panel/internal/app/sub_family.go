package app

import (
	"regexp"
	"strings"
)

// Ordered like dashboard/clients.ts so the API and offline journal agree.
type devicePatterns []struct {
	pattern *regexp.Regexp
	family  string
}

func newDevicePatterns() devicePatterns {
	return devicePatterns{
		{regexp.MustCompile(`(?i)hiddify`), "Hiddify"},
		{regexp.MustCompile(`(?i)v2rayng`), "v2rayNG"},
		{regexp.MustCompile(`(?i)v2rayn`), "v2rayN"},
		{regexp.MustCompile(`(?i)nekobox|nekoray`), "NekoBox"},
		{regexp.MustCompile(`(?i)sing-box|\bsf[aim]/`), "sing-box"},
		{regexp.MustCompile(`(?i)mihomo|clash\.?meta`), "Clash.Meta"},
		{regexp.MustCompile(`(?i)clash`), "Clash"},
		{regexp.MustCompile(`(?i)streisand`), "Streisand"},
		{regexp.MustCompile(`(?i)shadowrocket`), "Shadowrocket"},
		{regexp.MustCompile(`(?i)stash`), "Stash"},
		{regexp.MustCompile(`(?i)happ`), "Happ"},
		{regexp.MustCompile(`(?i)v2box`), "V2Box"},
		{regexp.MustCompile(`(?i)karing`), "Karing"},
		{regexp.MustCompile(`(?i)loon`), "Loon"},
		{regexp.MustCompile(`(?i)surfboard`), "Surfboard"},
		{regexp.MustCompile(`(?i)surge`), "Surge"},
		{regexp.MustCompile(`(?i)quantumult`), "Quantumult"},
		{regexp.MustCompile(`(?i)throne`), "Throne"},
		{regexp.MustCompile(`(?i)foxray`), "FoXray"},
		{regexp.MustCompile(`(?i)mozilla|chrome|safari|gecko|curl|wget|python|go-http|okhttp`), "Browser/Script"},
	}
}

func (patterns devicePatterns) family(s string) string {
	if s == "" {
		return ""
	}
	if strings.TrimSpace(s) == "" {
		return "Unknown"
	}
	for _, p := range patterns {
		if p.pattern.MatchString(s) {
			return p.family
		}
	}
	return "Other"
}
