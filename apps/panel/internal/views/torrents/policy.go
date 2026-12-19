// Package torrents serves the operator's BitTorrent observation settings and recorded attempts.
package torrents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"slices"
	"sort"
	"strings"
)

type Policy struct {
	Recording     bool   `json:"recording"`
	RetentionDays int    `json:"retentionDays"`
	Threshold     int    `json:"threshold"`
	WindowHours   int    `json:"windowHours"`
	Action        string `json:"action"`
}

func defaultPolicy() Policy {
	return Policy{RetentionDays: 30, Threshold: 100, WindowHours: 1, Action: "record"}
}
func actions() []string { return []string{"record", "notify", "disable"} }

type settingsResponse struct {
	Policy
	SupportedActions []string `json:"supportedActions"`
}

func response(p Policy) settingsResponse { return settingsResponse{p, actions()} }
func changes(a, b Policy) []string {
	var out []string
	if a.Recording != b.Recording {
		out = append(out, "recording")
	}
	if a.RetentionDays != b.RetentionDays {
		out = append(out, "retentionDays")
	}
	if a.Threshold != b.Threshold {
		out = append(out, "threshold")
	}
	if a.WindowHours != b.WindowHours {
		out = append(out, "windowHours")
	}
	if a.Action != b.Action {
		out = append(out, "action")
	}
	return out
}
func confirmationRequired(a, b Policy) bool {
	return b.Recording && b.Action == "disable" && (!a.Recording || a.Action != "disable" || a.Threshold != b.Threshold || a.WindowHours != b.WindowHours)
}
func parsePolicy(value any, allowConfirm bool, keyOrder func() []string) (Policy, bool, *kernel.Refusal) {
	var c httpjson.Check
	fields, ok := value.(map[string]any)
	if !ok {
		c.Issue(httpjson.BodyTypeIssue("object", []any{}, value))
		return Policy{}, false, c.Refusal()
	}
	read := func(k string) any {
		v, found := fields[k]
		if !found {
			return httpjson.AbsentBody{}
		}
		return v
	}
	boolean := func(k string) bool {
		v := read(k)
		b, ok := v.(bool)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("boolean", []any{k}, v))
		}
		return b
	}
	integer := func(k string, maxNum float64) int {
		v := read(k)
		num, ok := v.(json.Number)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("number", []any{k}, v))
			return 0
		}
		one := 1.0
		n, _ := c.Number(k, num.String(), httpjson.NumberRules{Int: true, Min: &one, Max: &maxNum})
		return int(n)
	}
	p := Policy{}
	p.Recording = boolean("recording")
	p.RetentionDays = integer("retentionDays", 365)
	p.Threshold = integer("threshold", 100000)
	wh, ok := read("windowHours").(json.Number)
	n, _ := wh.Float64()
	if ok && (n == 1 || n == 24) {
		p.WindowHours = int(n)
	} else {
		sub := func(i int, msg string) []any {
			return []any{map[string]any{"code": "invalid_value", "values": []int{i}, "path": []any{}, "message": msg}}
		}
		c.Issue(map[string]any{"code": "invalid_union", "errors": []any{sub(1, "Invalid input: expected 1"), sub(24, "Invalid input: expected 24")}, "path": []any{"windowHours"}, "message": "Invalid input"})
	}
	p.Action, _ = read("action").(string)
	c.Enum("action", p.Action, actions())
	confirm := false
	if _, ok := fields["confirmAutoDisable"]; allowConfirm && ok {
		confirm = boolean("confirmAutoDisable")
	}
	unknown := []string{}
	for k := range fields {
		if !slices.Contains([]string{"recording", "retentionDays", "threshold", "windowHours", "action"}, k) && (!allowConfirm || k != "confirmAutoDisable") {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		if len(unknown) > 1 && keyOrder != nil {
			order := map[string]int{}
			for i, k := range keyOrder() {
				order[k] = i
			}
			sort.Slice(unknown, func(i, j int) bool { return order[unknown[i]] < order[unknown[j]] })
		}
		noun := "key"
		if len(unknown) > 1 {
			noun = "keys"
		}
		quoted := make([]string, len(unknown))
		for i, k := range unknown {
			b, _ := json.Marshal(k)
			quoted[i] = string(b)
		}
		c.Issue(map[string]any{"code": "unrecognized_keys", "keys": unknown, "path": []any{}, "message": "Unrecognized " + noun + ": " + strings.Join(quoted, ", ")})
	}
	return p, confirm, c.Refusal()
}
func savedPolicy(b []byte) (Policy, error) {
	var value any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&value); err != nil {
		return Policy{}, fmt.Errorf("decode saved recording policy: %w", err)
	}
	p, _, rf := parsePolicy(value, false, func() []string { return httpjson.ObjectKeys(b) })
	if rf != nil {
		return Policy{}, rf
	}
	return p, nil
}
