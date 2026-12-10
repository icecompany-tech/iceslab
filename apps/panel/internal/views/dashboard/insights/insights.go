// Package insights reads subscription request analytics and the device distribution.
package insights

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	"math"
	"regexp"
	"slices"
	"strings"
)

type familyRule struct {
	pattern, label string
	match          *regexp.Regexp
}

func familyRules() []familyRule {
	rules := []familyRule{
		{pattern: "hiddify", label: "Hiddify"}, {pattern: "v2rayng", label: "v2rayNG"}, {pattern: "v2rayn", label: "v2rayN"}, {pattern: "nekobox|nekoray", label: "NekoBox"},
		{pattern: `sing-box|\bsf[aim]/`, label: "sing-box"}, {pattern: `mihomo|clash\.?meta`, label: "Clash.Meta"}, {pattern: "clash", label: "Clash"}, {pattern: "streisand", label: "Streisand"},
		{pattern: "shadowrocket", label: "Shadowrocket"}, {pattern: "stash", label: "Stash"}, {pattern: "happ", label: "Happ"}, {pattern: "v2box", label: "V2Box"}, {pattern: "karing", label: "Karing"},
		{pattern: "loon", label: "Loon"}, {pattern: "surfboard", label: "Surfboard"}, {pattern: "surge", label: "Surge"}, {pattern: "quantumult", label: "Quantumult"}, {pattern: "throne", label: "Throne"}, {pattern: "foxray", label: "FoXray"},
		{pattern: "mozilla|chrome|safari|gecko|curl|wget|python|go-http|okhttp", label: "Browser/Script"}}
	for i := range rules {
		rules[i].match = regexp.MustCompile(rules[i].pattern)
	}
	return rules
}
func family(agent *string, rules []familyRule) string {
	if agent == nil || names.Trim(*agent) == "" {
		return "Unknown"
	}
	// Fastify uses RegExp i without the Unicode flag. A non-ASCII code point that
	// folds to an ASCII letter (e.g. Kelvin sign) does not match an ASCII pattern.
	ascii := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, *agent)
	for _, rule := range rules {
		if rule.match.MatchString(ascii) {
			return rule.label
		}
	}
	return "Other"
}

type clientCount struct {
	Client string `json:"client"`
	Count  int64  `json:"count"`
}
type deviceBucket struct {
	Bucket string `json:"bucket"`
	Users  int64  `json:"users"`
}
type requestSummary struct {
	Total       int64         `json:"total"`
	UniqueUsers int64         `json:"uniqueUsers"`
	ByClient    []clientCount `json:"byClient"`
	ByHourUTC   [24]int64     `json:"byHourUtc"`
}
type deviceSummary struct {
	TotalDevices      int64          `json:"totalDevices"`
	UsersWithDevices  int64          `json:"usersWithDevices"`
	AvgDevicesPerUser float64        `json:"avgDevicesPerUser"`
	Distribution      []deviceBucket `json:"distribution"`
	AtOrOverLimit     int64          `json:"atOrOverLimit"`
}
type summary struct {
	WindowDays  int            `json:"windowDays"`
	SubRequests requestSummary `json:"subRequests"`
	HWID        deviceSummary  `json:"hwid"`
}

func windowDays(raw []string) int {
	if len(raw) == 0 || (len(raw) == 1 && raw[0] == "") {
		return 7
	}
	var check httpjson.Check
	n, ok := check.Number("days", strings.Join(raw, ","), httpjson.NumberRules{})
	if !ok {
		return 7
	}
	return int(max(1, min(90, math.Floor(n))))
}

type filter struct {
	days, skip, take int
	client, search   string
	host             *uuid.UUID
}
type requestList struct {
	Rows          json.RawMessage `json:"rows"`
	Total         int64           `json:"total"`
	Users         int64           `json:"users"`
	Clients       json.RawMessage `json:"clients"`
	ByHourUTC     []int64         `json:"byHourUtc"`
	HostChangedAt *string         `json:"hostChangedAt"`
}

func sortClients(clients []clientCount) {
	slices.SortStableFunc(clients, func(a, b clientCount) int {
		switch {
		case a.Count > b.Count:
			return -1
		case a.Count < b.Count:
			return 1
		default:
			return 0
		}
	})
}
