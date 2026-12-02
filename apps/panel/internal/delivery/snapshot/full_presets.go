package snapshot

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"unicode/utf16"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/pgconv"
)

var deviceListRef = regexp.MustCompile(`^ext(?:-ip)?:(rs-[a-f0-9]{26}):list$`)

type deviceListBudget struct{ entries, chars int }

func (b *deviceListBudget) add(s string) bool {
	b.entries++
	for _, r := range s {
		b.chars += utf16.RuneLen(r)
	}
	return b.entries <= 65536 && b.chars <= 4<<20
}

func readDevicePresets(ctx context.Context, q *sqlcgen.Queries) (map[string][]render.DeviceRouteRule, error) {
	rows, err := q.FullConfigPresets(ctx)
	if err != nil {
		return nil, fmt.Errorf("assigned device presets: %w", err)
	}
	out := make(map[string][]render.DeviceRouteRule, len(rows))
	for _, r := range rows {
		var rules []render.DeviceRouteRule
		if json.Unmarshal(r.Rules, &rules) != nil {
			continue
		}
		slugs, valid := presetListSlugs(rules)
		if !valid {
			continue
		}
		if len(slugs) > 0 {
			lists, ok, err := readPresetLists(ctx, q, slugs)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			rules, ok = expandPresetLists(rules, lists)
			if !ok {
				continue
			}
		}
		if configFits(rules, maxPresetPayload) {
			out[pgconv.UUID(r.ID)] = rules
		}
	}
	return out, nil
}

func presetListSlugs(rules []render.DeviceRouteRule) ([]string, bool) {
	var slugs []string
	seen := map[string]bool{}
	for _, r := range rules {
		if r.Match == nil || (r.Action != "direct" && r.Action != "block" && r.Action != "proxy") {
			return nil, false
		}
		for _, m := range r.Match {
			if ref := deviceListRef.FindStringSubmatch(m); ref != nil && !seen[ref[1]] {
				seen[ref[1]] = true
				slugs = append(slugs, ref[1])
			}
		}
	}
	return slugs, true
}

// Blackhole charges even duplicate list entries against the input budget,
// then charges the distinct expanded matchers within each rule against the output budget.
func readPresetLists(ctx context.Context, q *sqlcgen.Queries, slugs []string) (map[string][]string, bool, error) {
	out := make(map[string][]string, len(slugs))
	var budget deviceListBudget
	for len(slugs) > 0 {
		n := min(4, len(slugs))
		rows, err := q.FullConfigDeviceLists(ctx, slugs[:n])
		if err != nil {
			return nil, false, fmt.Errorf("device rule lists: %w", err)
		}
		slugs = slugs[n:]
		for _, row := range rows {
			var entries []string
			if json.Unmarshal(row.Entries, &entries) != nil || entries == nil {
				return nil, false, nil
			}
			for _, entry := range entries {
				if !budget.add(entry) {
					return nil, false, nil
				}
			}
			prefix := "ext:"
			if row.Kind == "geoip" {
				prefix = "ext-ip:"
			}
			out[prefix+row.Name+":list"] = entries
		}
	}
	return out, true, nil
}

func expandPresetLists(rules []render.DeviceRouteRule, lists map[string][]string) ([]render.DeviceRouteRule, bool) {
	out := make([]render.DeviceRouteRule, 0, len(rules))
	var budget deviceListBudget
	for _, r := range rules {
		match := []string{}
		seen := map[string]bool{}
		input := map[string]bool{}
		for _, m := range r.Match {
			if input[m] {
				continue
			}
			input[m] = true
			items := []string{m}
			if deviceListRef.MatchString(m) {
				var ok bool
				items, ok = lists[m]
				if !ok {
					return nil, false
				}
			}
			for _, item := range items {
				if seen[item] {
					continue
				}
				if !budget.add(item) {
					return nil, false
				}
				seen[item] = true
				match = append(match, item)
			}
		}
		if len(match) > 0 {
			r.Match = match
			out = append(out, r)
		}
	}
	return out, true
}
