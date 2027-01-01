package xray

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const tcpPrefix = "ice-profile-tcp-"

var profileSOCKS = regexp.MustCompile(`^cascade-link-out-chain-d(0|[1-9][0-9]{0,2})(?:-p([1-9][0-9]{0,2}))?$`)
var errProfileTCP = errors.New("invalid Xray profile TCP handoff")

type tcpObject map[string]json.RawMessage

func tcpJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func validateProfileHandoff(raw json.RawMessage, tag, route string) error {
	var ob struct {
		Protocol string
		Settings struct {
			Redirect string
			Servers  []struct {
				Address string
				Port    int
				Users   []struct{ User, Pass string }
			}
		}
	}
	m := profileSOCKS.FindStringSubmatch(tag)
	if m == nil || json.Unmarshal(raw, &ob) != nil {
		return errProfileTCP
	}
	dir, _ := strconv.Atoi(m[1])
	if dir > 255 {
		return errProfileTCP
	}
	ordinary := m[2] == "" && !specialProfileRoute(route)
	if ordinary && ob.Protocol == "freedom" {
		host, port, err := net.SplitHostPort(ob.Settings.Redirect)
		n, portErr := strconv.ParseUint(port, 10, 16)
		if err == nil && portErr == nil && n != 0 && net.ParseIP(host).IsLoopback() {
			return nil
		}
		return errProfileTCP
	}
	if ob.Protocol != "socks" || len(ob.Settings.Servers) != 1 {
		return errProfileTCP
	}
	server := ob.Settings.Servers[0]
	if server.Address != "127.0.0.1" || server.Port < 1 || server.Port > 65535 ||
		len(server.Users) != 1 || server.Users[0].User == "" || server.Users[0].Pass == "" {
		return errProfileTCP
	}
	user := server.Users[0].User
	// Older ordinary directions had a single named account on an explicit
	// loopback port. Keep the original outbound behind the revocable relay.
	// Numbered accounts retain their direction port and profile binding.
	numbered := len(user) > 1 && user[0] == 'p' && strings.Trim(user[1:], "0123456789") == ""
	if ordinary && !numbered {
		return nil
	}
	suffix := m[2]
	if suffix == "" {
		suffix = "0"
	}
	if server.Port != 26000+dir || user != "p"+suffix {
		return errProfileTCP
	}
	return nil
}

// A more specific denial ahead of a surviving Direct rule must retire
// the old connection too. Normalize away unrelated members of the same
// ACL while preserving the matching conditions for this principal.
type profileMatch struct {
	users, routes map[string]bool
	digest        [32]byte
	requiresName  bool
}

// Xray uses the first matching rule. A session on a later path already
// failed all prior predicates for this principal. Removing one cannot
// invalidate that session, but adding a new one requires a fresh stream.
// Keep the candidate separate until publication so a failed render cannot
// weaken the next comparison.
type profilePath struct {
	*profileTCP
	grant  [32]byte
	before []profileMatch
}

func profilePrefix(matches []profileMatch, user, route string, literal bool) map[[32]byte]bool {
	predicates := make(map[[32]byte]bool)
	for _, m := range matches {
		if literal && m.requiresName {
			continue
		}
		if len(m.users) > 0 && !m.users[user] || len(m.routes) > 0 && !m.routes[route] {
			continue
		}
		predicates[m.digest] = true
	}
	return predicates
}

func (p *profilePath) reuse(before []profileMatch, route string, literal bool) *profilePath {
	was := profilePrefix(p.before, p.owner, route, literal)
	now := profilePrefix(before, p.owner, route, literal)
	for k := range now {
		if !was[k] {
			return nil
		}
	}
	// Never keep slices pointing into an earlier drawing.
	return &profilePath{profileTCP: p.profileTCP, grant: p.grant, before: before}
}

func matchProfileRule(b json.RawMessage, users []string, route string) (profileMatch, error) {
	var fields tcpObject
	var m profileMatch
	if json.Unmarshal(b, &fields) != nil {
		return m, errProfileTCP
	}
	delete(fields, "user")
	delete(fields, "vlessRoute")
	// A preceding predicate still excludes exactly the same traffic if its
	// action changes from an allowed exit to blocked. The current rule's
	// own destination is part of the path key below.
	delete(fields, "outboundTag")
	m.digest = sha256.Sum256(tcpJSON(fields))
	var domains []string
	m.requiresName = json.Unmarshal(fields["domain"], &domains) == nil && len(domains) > 0
	if len(users) > 0 {
		m.users = make(map[string]bool, len(users))
		for _, u := range users {
			m.users[u] = true
		}
	}
	if route != "" {
		m.routes = map[string]bool{}
		for _, tag := range strings.Split(route, ",") {
			m.routes[tag] = true
		}
	}
	return m, nil
}

// Prepare the private copies after policy expansion, so a Google override
// is keyed by both its incoming profile and its actual authorized exit.
// Both TCP and VLESS UDP associations must cross a revocable stream.
// The internal inbound sends them to the original transport, including
// its SOCKS credentials and UDP ASSOCIATE support.
func (a *Adapter) profileTCPConfig(blob []byte, old profilePaths) (result []byte, next profilePaths, err error) {
	var doc, router tcpObject
	var out, rules []json.RawMessage
	if json.Unmarshal(blob, &doc) != nil || json.Unmarshal(doc["routing"], &router) != nil || json.Unmarshal(router["rules"], &rules) != nil || json.Unmarshal(doc["outbounds"], &out) != nil {
		return nil, nil, errProfileTCP
	}
	byTag := map[string]json.RawMessage{}
	plainVLESS := map[string]bool{}
	for _, b := range out {
		var o struct{ Tag, Protocol string }
		if json.Unmarshal(b, &o) != nil || strings.HasPrefix(o.Tag, tcpPrefix) {
			return nil, nil, errProfileTCP
		}
		// Plain, non-SOCKS VLESS links share the direction tag. They
		// retain ordinary drain semantics and have no Chain accounts.
		if door := profileSOCKS.FindStringSubmatch(o.Tag); door != nil {
			if byTag[o.Tag] != nil || plainVLESS[o.Tag] {
				return nil, nil, errProfileTCP
			}
			if door[2] == "" && o.Protocol == "vless" {
				plainVLESS[o.Tag] = true
				continue
			}
			byTag[o.Tag] = b
		}
	}
	if len(byTag) == 0 {
		return blob, nil, nil
	}
	hops, internal, err := a.profileLocalHops(doc, out, rules)
	if err != nil {
		return nil, nil, err
	}
	paths := profilePaths{}
	previous := map[[32]byte]string{}
	for tag, p := range old {
		previous[p.grant] = tag
	}
	drawn := map[[32]byte]string{}
	defer func() {
		if err != nil {
			paths.retireExcept(old)
		}
	}()
	var rendered []json.RawMessage
	budget := 16 << 20
	// Bound both drawings independently, including initial preparation.
	matchBudget := 16 << 20
	clauses, err := splitPlainDestinations(rules, byTag)
	if err != nil {
		return nil, nil, err
	}
	matches := make([]profileMatch, 0, len(clauses))
	for _, clause := range clauses {
		b := clause.raw
		var rule struct {
			OutboundTag, VlessRoute, Network string
			User                             []string
		}
		if json.Unmarshal(b, &rule) != nil {
			return nil, nil, errProfileTCP
		}
		m, e := matchProfileRule(b, rule.User, rule.VlessRoute)
		if e != nil {
			return nil, nil, e
		}
		matches = append(matches, m)
		native := rule.OutboundTag == "direct" || rule.OutboundTag == "warp"
		socks := profileSOCKS.FindStringSubmatch(rule.OutboundTag)
		scoped := len(rule.User) != 0 && rule.VlessRoute != ""
		unmanaged := plainVLESS[rule.OutboundTag] || !native && socks == nil
		legacy := !scoped && (socks == nil || socks[2] == "") && !specialProfileRoute(rule.VlessRoute)
		if unmanaged || legacy {
			rendered = append(rendered, b)
			continue
		}
		if !scoped || !validGateTag(rule.VlessRoute) || rule.VlessRoute == "0" || (socks != nil && socks[2] != "" && !specialProfileRoute(rule.VlessRoute)) || (rule.Network != "" && rule.Network != "tcp" && rule.Network != "udp" && rule.Network != "tcp,udp" && rule.Network != "udp,tcp") {
			return nil, nil, errProfileTCP
		}
		var fields tcpObject
		if json.Unmarshal(b, &fields) != nil {
			return nil, nil, errProfileTCP
		}
		hop := hops[rule.OutboundTag]
		target := hop.address
		if target == "" || (!native && validateProfileHandoff(byTag[rule.OutboundTag], rule.OutboundTag, rule.VlessRoute) != nil) {
			return nil, nil, errProfileTCP
		}
		for _, user := range rule.User {
			if user == "" {
				return nil, nil, errProfileTCP
			}
			grant := sha256.Sum256(tcpJSON([]any{user, rule.VlessRoute, m.digest, clause.literal, rule.OutboundTag, byTag[rule.OutboundTag]}))
			// Identical later clauses for the same user are shadowed.
			tag := drawn[grant]
			if tag == "" {
				before := matches[:len(matches)-1]
				if len(before) > matchBudget {
					return nil, nil, errProfileTCP
				}
				matchBudget -= len(before)
				var p *profilePath
				if prior := previous[grant]; prior != "" {
					p = old[prior].reuse(before, rule.VlessRoute, clause.literal)
					if p != nil {
						tag = prior
					}
				}
				if p == nil {
					relay, err := newProfileTCP(target, user)
					if err != nil {
						return nil, nil, fmt.Errorf("prepare profile TCP: %w", err)
					}
					p = &profilePath{profileTCP: relay, grant: grant, before: before}
					tag = tcpPrefix + uuid.NewString()
				}
				drawn[grant] = tag
				paths[tag] = p
				port := p.listener.Addr().(*net.TCPAddr).Port
				outbound := hop.outbound(tag, port)
				out = append(out, outbound)
				budget -= len(outbound)
			}
			fields["outboundTag"] = tcpJSON(tag)
			fields["user"] = tcpJSON([]string{user})
			gate := tcpJSON(fields)
			budget -= len(gate)
			if budget < 0 {
				return nil, nil, errProfileTCP
			}
			rendered = append(rendered, gate)
		}
	}
	if len(paths) == 0 && len(internal) == 0 {
		return blob, nil, nil
	}
	doc["outbounds"] = tcpJSON(out)
	router["rules"] = tcpJSON(append(internal, rendered...))
	doc["routing"] = tcpJSON(router)
	raw, e := json.MarshalIndent(doc, "", "  ")
	return raw, paths, e
}
