package xray

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
)

// A node policy is allowed to choose a different exit only after the
// incoming VLESS profile has passed its own user gate. For each closed
// direction put a gated copy of the policy immediately before its door.
// The final trap then catches every ungranted (profile,user) pair before
// the original policy can run. Ordinary traffic and open legacy directions
// still use the original policy, in the original order.
func gateEntryPolicy(policy []any, narrow, doors []json.RawMessage, drawn map[string]bool) ([]any, []json.RawMessage, error) {
	covered, err := entryTrap(narrow, doors)
	if err != nil {
		return nil, nil, err
	}
	if len(policy) == 0 {
		return policy, doors, nil
	}
	profiles, err := chainProfileDoors(doors, drawn)
	if err != nil {
		return nil, nil, err
	}
	if len(covered) == 0 && len(profiles) == 0 {
		return policy, doors, nil
	}
	var deniedIP map[string]bool
	if len(profiles) > 0 {
		deniedIP, err = profileIPDenials(narrow)
		if err != nil {
			return nil, nil, err
		}
	}
	var last json.RawMessage
	if len(covered) > 0 {
		last = doors[len(doors)-1]
		doors = doors[:len(doors)-1]
	}
	var gated []any
	var open []json.RawMessage
	// Bound the expansion of two independently operator-controlled lists.
	// Refuse the entire render rather than emitting a partial gate.
	remaining := 16 << 20
	for _, raw := range doors {
		var d struct {
			Type        string
			VlessRoute  string
			User        []string
			Network     string
			OutboundTag string
			BalancerTag string
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&d) != nil || d.Type != "field" || d.VlessRoute == "" || (d.Network != "" && d.Network != "tcp,udp") ||
			(d.OutboundTag == "") == (d.BalancerTag == "") {
			return nil, nil, errEntryPolicy
		}
		tags := strings.Split(d.VlessRoute, ",")
		closed := covered[tags[0]]
		for _, tag := range tags {
			if !validGateTag(tag) || covered[tag] != closed {
				return nil, nil, errEntryPolicy
			}
		}
		profile := profiles[d.OutboundTag]
		if !closed && profile.suffix == "" {
			open = append(open, raw)
			continue
		}
		allowed := make(map[string]bool, len(d.User))
		for _, id := range d.User {
			allowed[id] = true
		}
		for _, item := range policy {
			rule := item.(map[string]any) // output of buildPolicyRules
			users := d.User
			if requested, ok := rule["user"].([]string); ok {
				users = nil
				for _, id := range requested {
					if !closed || allowed[id] {
						users = append(users, id)
					}
				}
				if len(users) == 0 {
					continue
				}
			}
			scoped := maps.Clone(rule)
			scoped["vlessRoute"] = d.VlessRoute
			if len(users) > 0 {
				scoped["user"] = users
			}
			for _, part := range splitChainProfileRule(scoped, profile.suffix, profiles, deniedIP[d.VlessRoute]) {
				encoded, err := json.Marshal(part)
				if err != nil || len(encoded) > remaining {
					return nil, nil, errEntryPolicy
				}
				remaining -= len(encoded)
				gated = append(gated, json.RawMessage(encoded))
			}
		}
		gated = append(gated, raw)
	}
	if last != nil {
		gated = append(gated, last)
	}
	return append(gated, policy...), open, nil
}

// A closed door or a scoped exception is not safe without a last,
// unconditional block for all its route values. A fragment with only
// open legacy directions has no such marker and remains unchanged.
func entryTrap(narrow, doors []json.RawMessage) (map[string]bool, error) {
	covered := map[string]bool{}
	if len(doors) > 0 {
		last := doors[len(doors)-1]
		var trap struct{ Type, VlessRoute, OutboundTag string }
		if json.Unmarshal(last, &trap) != nil {
			return nil, errEntryPolicy
		}
		if trap.VlessRoute != "" && trap.OutboundTag == "blocked" {
			var fields map[string]json.RawMessage
			if json.Unmarshal(last, &fields) != nil || len(fields) != 3 || trap.Type != "field" {
				return nil, errEntryPolicy
			}
			for _, tag := range strings.Split(trap.VlessRoute, ",") {
				if !validGateTag(tag) || covered[tag] {
					return nil, errEntryPolicy
				}
				covered[tag] = true
			}
			doors = doors[:len(doors)-1]
		}
	}
	for i, group := range [][]json.RawMessage{narrow, doors} {
		for _, raw := range group {
			var r struct {
				VlessRoute  string
				OutboundTag string
				User        json.RawMessage
			}
			if json.Unmarshal(raw, &r) != nil {
				return nil, errEntryPolicy
			}
			if r.VlessRoute == "" {
				continue
			}
			if i == 1 && r.OutboundTag == "blocked" {
				return nil, errEntryPolicy
			}
			scoped := len(r.User) > 0
			for _, tag := range strings.Split(r.VlessRoute, ",") {
				if covered[tag] != scoped {
					return nil, errEntryPolicy
				}
			}
			if scoped {
				var ids []string
				if json.Unmarshal(r.User, &ids) != nil || len(ids) == 0 {
					return nil, errEntryPolicy
				}
				for _, id := range ids {
					if !canonicalSourceUUID(id) {
						return nil, errEntryPolicy
					}
				}
			}
		}
	}
	return covered, nil
}

var errEntryPolicy = errors.New("cannot preserve VLESS profile gate in node policy")

func validGateTag(s string) bool {
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && strconv.FormatUint(n, 10) == s
}
