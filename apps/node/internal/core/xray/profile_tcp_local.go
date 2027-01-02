package xray

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// A private VLESS stream carries TCP and UDP back into the same Xray.
// The inbound tag selects the original SOCKS, Direct or WARP outbound.
// Keep the inbound stable across ACL changes so other grants stay live.
// The random address and credential belong to a single adapter lifetime.
type profileHop struct{ address, credential string }

func (a *Adapter) profileLocalHops(doc tcpObject, out, rules []json.RawMessage) (map[string]profileHop, []json.RawMessage, error) {
	var in []json.RawMessage
	if json.Unmarshal(doc["inbounds"], &in) != nil {
		return nil, nil, errProfileTCP
	}
	for _, b := range in {
		var i struct{ Tag string }
		if json.Unmarshal(b, &i) != nil || strings.HasPrefix(i.Tag, tcpPrefix) {
			return nil, nil, errProfileTCP
		}
	}
	if a.profileHops == nil {
		a.profileHops = map[string]profileHop{}
	}
	enabled := map[string]bool{}
	for _, b := range rules {
		var rule struct {
			OutboundTag, VlessRoute, Network string
			User                             []string
		}
		if json.Unmarshal(b, &rule) != nil {
			return nil, nil, errProfileTCP
		}
		if validGateTag(rule.VlessRoute) && len(rule.User) > 0 {
			enabled[rule.OutboundTag] = true
		}
	}
	hops := map[string]profileHop{}
	var internal []json.RawMessage
	for _, b := range out {
		var o struct{ Tag, Protocol string }
		if json.Unmarshal(b, &o) != nil {
			return nil, nil, errProfileTCP
		}
		if o.Tag != "direct" && o.Tag != "warp" && (!profileSOCKS.MatchString(o.Tag) || o.Protocol == "vless") {
			continue
		}
		if _, exists := hops[o.Tag]; exists {
			return nil, nil, errProfileTCP
		}
		h, exists := a.profileHops[o.Tag]
		if !exists {
			h = profileHop{address: "@ice-entry-" + uuid.NewString(), credential: uuid.NewString()}
			a.profileHops[o.Tag] = h
		}
		hops[o.Tag] = h
		tag := tcpPrefix + "in-" + o.Tag
		in = append(in, tcpJSON(map[string]any{
			"tag": tag, "protocol": "vless", "listen": h.address,
			"settings": map[string]any{"decryption": "none", "clients": []any{map[string]any{"id": h.credential}}},
		}))
		dest := "blocked"
		if enabled[o.Tag] {
			dest = o.Tag
		}
		internal = append(internal, tcpJSON(map[string]any{"type": "field", "inboundTag": []string{tag}, "outboundTag": dest}))
	}
	doc["inbounds"] = tcpJSON(in)
	return hops, internal, nil
}

type profileClause struct {
	raw     json.RawMessage
	literal bool
}

// Split only unconditional plain SOCKS doors. The name rule is adjacent
// to its original fallback and uses the same user, route and transport.
// A domain-only policy change must retire old hostname streams without
// tearing down IP associations. No IP resolution is needed for this test.
func splitPlainDestinations(rules []json.RawMessage, links map[string]json.RawMessage) ([]profileClause, error) {
	out := make([]profileClause, 0, len(rules))
	for _, raw := range rules {
		var r struct {
			Type, VlessRoute, OutboundTag, Network string
			User                                   []string
		}
		if json.Unmarshal(raw, &r) != nil {
			return nil, errProfileTCP
		}
		plain := links[r.OutboundTag] != nil && r.Type == "field" && len(r.User) > 0 && validGateTag(r.VlessRoute) && !specialProfileRoute(r.VlessRoute)
		if plain {
			var fields tcpObject
			if json.Unmarshal(raw, &fields) != nil {
				return nil, errProfileTCP
			}
			for k := range fields {
				switch k {
				case "type", "vlessRoute", "outboundTag", "network", "user":
				default:
					plain = false
				}
			}
			if plain {
				fields["domain"] = tcpJSON([]string{"regexp:(?s)."})
				out = append(out, profileClause{raw: tcpJSON(fields)})
			}
		}
		out = append(out, profileClause{raw: raw, literal: plain})
	}
	return out, nil
}

func specialProfileRoute(value string) bool {
	tag, err := strconv.ParseUint(value, 10, 16)
	// Plain directions 1..255 and the ordinary Auto tag 65535 are independent.
	return err == nil && tag > 255 && tag < 65535
}

func (h profileHop) outbound(tag string, port int) json.RawMessage {
	return tcpJSON(map[string]any{
		"tag": tag, "protocol": "vless", "settings": map[string]any{
			"vnext": []any{map[string]any{"address": "127.0.0.1", "port": port, "users": []any{map[string]any{"id": h.credential, "encryption": "none"}}}},
		},
	})
}
