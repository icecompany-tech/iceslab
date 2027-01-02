package xray

import (
	"encoding/json"
	"maps"
	"strconv"
	"strings"
)

// Chain applies block/direct exceptions by the authenticated SOCKS username.
// A domain policy may change dN but must never replace pN with the plain p0.
// Index the actual destination doors, since the node policy's Users list
// authorizes a direction across all ordinals, not a particular profile.
type chainProfileDoor struct {
	suffix  string
	users   []string
	allowed map[string]bool
}

func chainProfileDoors(doors []json.RawMessage, drawn map[string]bool) (map[string]chainProfileDoor, error) {
	var profiles map[string]chainProfileDoor
	for _, raw := range doors {
		var d struct {
			OutboundTag, VlessRoute string
			User                    []string
		}
		if json.Unmarshal(raw, &d) != nil {
			return nil, errEntryPolicy
		}
		if !strings.HasPrefix(d.OutboundTag, "cascade-link-out-chain-d") || d.VlessRoute == "" {
			continue
		}
		route, err := strconv.ParseUint(d.VlessRoute, 10, 16)
		if err != nil || !validGateTag(d.VlessRoute) {
			return nil, errEntryPolicy
		}
		// The high byte is the policy ordinal, except for Auto's descending band.
		dir, ordinal := int(route&255), int(route>>8)
		if route >= 65535-254 {
			dir, ordinal = 0, 65535-int(route)
		} else if dir == 0 {
			return nil, errEntryPolicy
		}
		tag := "cascade-link-out-chain-d" + strconv.Itoa(dir)
		if ordinal == 0 {
			if d.OutboundTag != tag {
				return nil, errEntryPolicy
			}
			continue
		}
		suffix := "-p" + strconv.Itoa(ordinal)
		if tag+suffix != d.OutboundTag || !drawn[d.OutboundTag] || profiles[d.OutboundTag].suffix != "" {
			return nil, errEntryPolicy
		}
		if profiles == nil {
			profiles = make(map[string]chainProfileDoor)
		}
		p := chainProfileDoor{suffix: suffix, users: d.User}
		if len(d.User) > 0 {
			p.allowed = make(map[string]bool, len(d.User))
			for _, id := range d.User {
				p.allowed[id] = true
			}
		}
		profiles[d.OutboundTag] = p
	}
	return profiles, nil
}

// An absent destination grant is a denial at this rule's priority, not
// permission to continue to a broader match. A nil user list means everyone.
func splitChainProfileRule(scoped map[string]any, suffix string, profiles map[string]chainProfileDoor, denyIP bool) []map[string]any {
	exit := scoped["outboundTag"].(string)
	if suffix != "" && denyIP && (exit == "direct" || exit == "warp") && scoped["ip"] == nil {
		blocked := maps.Clone(scoped)
		blocked["outboundTag"] = "blocked"
		scoped["ip"] = []string{"0.0.0.0/0", "::/0"}
		return []map[string]any{scoped, blocked}
	}
	if suffix == "" || !handoverExitRe.MatchString(exit) {
		return []map[string]any{scoped}
	}
	dest, ok := profiles[exit+suffix]
	if !ok {
		scoped["outboundTag"] = "blocked"
		return []map[string]any{scoped}
	}
	scoped["outboundTag"] = exit + suffix
	if dest.allowed == nil {
		return []map[string]any{scoped}
	}
	denied := maps.Clone(scoped)
	denied["outboundTag"] = "blocked"
	users, _ := scoped["user"].([]string)
	if users == nil {
		scoped["user"] = dest.users
		return []map[string]any{scoped, denied}
	}
	var pass, block []string
	for _, id := range users {
		if dest.allowed[id] {
			pass = append(pass, id)
		} else {
			block = append(block, id)
		}
	}
	if len(pass) == 0 {
		return []map[string]any{denied}
	}
	if len(block) == 0 {
		return []map[string]any{scoped}
	}
	scoped["user"], denied["user"] = pass, block
	return []map[string]any{scoped, denied}
}

// IPIfNonMatch does not resolve a hostname before a matching Direct or
// WARP shortcut. Do not change DNS strategy for unrelated users. With
// a profile IP deny, permit only an already known address at that shortcut.
// Otherwise block the matched request before a broader rule can take it.
func profileIPDenials(narrow []json.RawMessage) (map[string]bool, error) {
	var denied map[string]bool
	for _, raw := range narrow {
		var r struct {
			VlessRoute, OutboundTag string
			IP                      []string
		}
		if json.Unmarshal(raw, &r) != nil {
			return nil, errEntryPolicy
		}
		if r.OutboundTag != "blocked" || r.VlessRoute == "" || len(r.IP) == 0 {
			continue
		}
		if denied == nil {
			denied = map[string]bool{}
		}
		for _, tag := range strings.Split(r.VlessRoute, ",") {
			denied[tag] = true
		}
	}
	return denied, nil
}
