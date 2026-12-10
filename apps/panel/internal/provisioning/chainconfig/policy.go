package chainconfig

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

// geoDirOnNode is GEO_DIR_ON_NODE (packages/shared/src/geo.ts:49).
const geoDirOnNode = "/etc/iceslab-node/geo"

func classify(raw string) string { return routing.NodePolicyEntry(raw) }

// SplitPolicyEntries is splitPolicyEntries: the entries by kind, trimmed, in order;
// the unreadable left out.
func SplitPolicyEntries(entries []string) (domain, ip []string) {
	for _, e := range entries {
		switch classify(e) {
		case "domain":
			domain = append(domain, names.Trim(e))
		case "ip":
			ip = append(ip, names.Trim(e))
		}
	}
	return domain, ip
}

type ruleSets struct {
	order []string
	refs  map[string]RuleSet
}

func (r *ruleSets) add(set, tag string) string {
	setTag := names.Lower(tag)
	name := "geo-" + set + "-" + setTag
	if r.refs == nil {
		r.refs = map[string]RuleSet{}
	}
	if _, ok := r.refs[name]; !ok {
		r.order = append(r.order, name)
		file := routing.ChainRuleSetFileName(set, setTag)
		r.refs[name] = RuleSet{Tag: name, Path: geoDirOnNode + "/" + file, File: file, Set: set, SetTag: setTag}
	}
	return name
}

// sorted is the rule-sets by tag, as localeCompare orders them.
func (r *ruleSets) sorted() []RuleSet {
	out := make([]RuleSet, 0, len(r.order))
	for _, n := range r.order {
		out = append(out, r.refs[n])
	}
	slices.SortStableFunc(out, func(a, b RuleSet) int { return names.Compare(a.Tag, b.Tag) })
	return out
}

func dedupe(list []string) []any {
	out := []any{}
	var seen []string
	for _, v := range list {
		if !slices.Contains(seen, v) {
			seen = append(seen, v)
			out = append(out, v)
		}
	}
	return out
}

// matchOf is the domain matchers of a list (chain-policy.ts:61-102).
func matchOf(entries []string, sets *ruleSets) map[string]any {
	var domain, suffix, keyword, regex, rs []string
	for _, entry := range entries {
		e := names.Trim(entry)
		if e == "" {
			continue
		}
		if ref := routing.ParseGeoRef(e, "domain"); ref != nil {
			if ref.Set == "geoip" || strings.HasPrefix(e, "ext-ip:") {
				continue
			}
			rs = append(rs, sets.add(ref.Set, ref.Tag))
			continue
		}
		switch {
		case strings.HasPrefix(e, "geoip:"):
		case strings.HasPrefix(e, "domain:"):
			v := strings.TrimPrefix(e, "domain:")
			domain = append(domain, v)
			suffix = append(suffix, "."+v)
		case strings.HasPrefix(e, "full:"):
			domain = append(domain, strings.TrimPrefix(e, "full:"))
		case strings.HasPrefix(e, "keyword:"):
			keyword = append(keyword, strings.TrimPrefix(e, "keyword:"))
		case strings.HasPrefix(e, "regexp:"):
			regex = append(regex, strings.TrimPrefix(e, "regexp:"))
		default:
			suffix = append(suffix, e)
		}
	}
	out := map[string]any{}
	for _, kv := range []struct {
		k string
		v []string
	}{{"domain", domain}, {"domain_suffix", suffix}, {"domain_keyword", keyword}, {"domain_regex", regex}, {"rule_set", rs}} {
		if len(kv.v) > 0 {
			out[kv.k] = dedupe(kv.v)
		}
	}
	return out
}

// ipMatchOf is the address matchers of a list (chain-policy.ts:117-139).
func ipMatchOf(entries []string, sets *ruleSets) map[string]any {
	var cidr, rs []string
	for _, raw := range entries {
		e := names.Trim(raw)
		if e == "" {
			continue
		}
		if ref := routing.ParseGeoRef(e, "ip"); ref != nil {
			rs = append(rs, sets.add(ref.Set, ref.Tag))
			continue
		}
		switch {
		case strings.Contains(e, "/"):
			cidr = append(cidr, e)
		case strings.Contains(e, ":"):
			cidr = append(cidr, e+"/128")
		default:
			cidr = append(cidr, e+"/32")
		}
	}
	out := map[string]any{}
	if len(cidr) > 0 {
		out["ip_cidr"] = dedupe(cidr)
	}
	if len(rs) > 0 {
		out["rule_set"] = dedupe(rs)
	}
	return out
}

// RoutePolicy is a route policy as stored: its lists in the operator's spelling.
type RoutePolicy struct {
	Ordinal                     int
	DirectDomains, BlockDomains []string
}

// PoliciesOf is chainPoliciesOf: the route policies an entry carries, by ordinal,
// and every rule-set they name once, by tag.
func PoliciesOf(policies []RoutePolicy) ([]Policy, []RuleSet) {
	sets := &ruleSets{}
	sorted := slices.Clone(policies)
	slices.SortStableFunc(sorted, func(a, b RoutePolicy) int { return a.Ordinal - b.Ordinal })
	out := make([]Policy, 0, len(sorted))
	for _, p := range sorted {
		_, blockIP := SplitPolicyEntries(p.BlockDomains)
		_, directIP := SplitPolicyEntries(p.DirectDomains)
		bIP, dIP := ipMatchOf(blockIP, sets), ipMatchOf(directIP, sets)
		blockDom, _ := SplitPolicyEntries(p.BlockDomains)
		directDom, _ := SplitPolicyEntries(p.DirectDomains)
		pol := Policy{Ordinal: p.Ordinal, Block: matchOf(blockDom, sets), Direct: matchOf(directDom, sets)}
		if len(bIP) > 0 {
			pol.BlockIP = bIP
		}
		if len(dIP) > 0 {
			pol.DirectIP = dIP
		}
		out = append(out, pol)
	}
	return out, sets.sorted()
}

// NodePolicyRule is a rule of a node policy as the push sends it.
type NodePolicyRule struct {
	Domain, IP, Protocol []string
	Port, Network        string
	Action               string
}

// IsPortList is isPortList (node-policies.schemas.ts:31-41).
func IsPortList(s string) bool {
	parts := strings.Split(s, ",")
	for _, raw := range parts {
		p := names.Trim(raw)
		m := regexp.MustCompile(`^(\d{1,5})(?:-(\d{1,5}))?$`).FindStringSubmatch(p)
		if m == nil {
			return false
		}
		lo, _ := strconv.Atoi(m[1])
		hi := lo
		if m[2] != "" {
			hi, _ = strconv.Atoi(m[2])
		}
		if lo < 1 || hi > 65535 || lo > hi {
			return false
		}
	}
	return len(parts) > 0
}

func portMatchOf(port string) map[string]any {
	out := map[string]any{}
	var ports []any
	var ranges []any
	for _, part := range strings.Split(port, ",") {
		p := names.Trim(part)
		if p == "" {
			continue
		}
		if dash := strings.Index(p, "-"); dash > 0 {
			ranges = append(ranges, names.Trim(p[:dash])+":"+names.Trim(p[dash+1:]))
		} else if regexp.MustCompile(`^\d+$`).MatchString(p) {
			n, _ := strconv.Atoi(p)
			ports = append(ports, n)
		}
	}
	if len(ports) > 0 {
		out["port"] = ports
	}
	if len(ranges) > 0 {
		out["port_range"] = ranges
	}
	return out
}

// NodePolicyOf is chainNodePolicyOf (chain-policy.ts:181-232): a node policy as route
// rules of an exit's chain, the rule-sets they name, and whether they route into WARP.
func NodePolicyOf(rules []NodePolicyRule) ([]map[string]any, []RuleSet, bool) {
	sets := &ruleSets{}
	var out []map[string]any
	resolved, usesWarp := false, false
	for _, r := range rules {
		if r.Action == "cascade" {
			continue
		}
		dom := matchOf(r.Domain, sets)
		ip := ipMatchOf(r.IP, sets)
		rest := portMatchOf(r.Port)
		if len(r.Protocol) > 0 {
			rest["protocol"] = r.Protocol
		}
		if r.Network != "" && r.Network != "tcp,udp" {
			rest["network"] = []string{r.Network}
		}
		action := map[string]any{"action": "route", "outbound": "direct"}
		switch r.Action {
		case "block":
			action = map[string]any{"action": "reject", "method": "drop"}
		case "warp":
			action["outbound"] = "warp"
			usesWarp = true
		}
		_, hasPort := rest["port"]
		_, hasRange := rest["port_range"]
		lost := (len(r.Domain) > 0 && len(dom) == 0) || (len(r.IP) > 0 && len(ip) == 0) ||
			(r.Port != "" && !hasPort && !hasRange)
		if lost {
			continue
		}
		if len(ip) > 0 && !resolved {
			out = append(out, map[string]any{"action": "resolve"})
			resolved = true
		}
		switch {
		case len(dom) > 0 && len(ip) > 0:
			sub := []any{dom, ip}
			if len(rest) > 0 {
				sub = append(sub, rest)
			}
			out = append(out, merged(map[string]any{"type": "logical", "mode": "and", "rules": sub}, action))
		case len(dom) == 0 && len(ip) == 0 && len(rest) == 0:
			out = append(out, merged(map[string]any{"network": []string{"tcp", "udp"}}, action))
		default:
			out = append(out, merged(dom, ip, rest, action))
		}
	}
	return out, sets.sorted(), usesWarp
}

// ParseLinkCred is parseLinkCred (cascade.config.ts:836-905): a stored leg credential,
// nil when it is not whole.
func ParseLinkCred(raw []byte) *LinkCred {
	var o map[string]any
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return nil
	}
	port, ok := o["port"].(float64)
	if !ok {
		return nil
	}
	str := func(m map[string]any, k string) (string, bool) {
		s, ok := m[k].(string)
		return s, ok
	}
	c := &LinkCred{Port: int(port)}
	tlsOf := func() *LinkTLS {
		t, ok := o["tls"].(map[string]any)
		if !ok {
			return nil
		}
		cert, ok1 := str(t, "certPem")
		key, ok2 := str(t, "keyPem")
		if !ok1 || !ok2 || cert == "" || key == "" {
			return nil
		}
		return &LinkTLS{CertPem: cert, KeyPem: key}
	}
	switch o["protocol"] {
	case "shadowsocks":
		psk, ok1 := str(o, "psk")
		method, ok2 := str(o, "method")
		if !ok1 || !ok2 {
			return nil
		}
		c.Protocol, c.Psk, c.Method = "shadowsocks", psk, method
		return c
	case "hy2":
		auth, ok1 := str(o, "authPassword")
		obfs, ok2 := str(o, "obfsPassword")
		t := tlsOf()
		if !ok1 || !ok2 || t == nil {
			return nil
		}
		c.Protocol, c.AuthPassword, c.ObfsPassword, c.TLS = "hy2", auth, obfs, t
		return c
	case "tuic":
		uuid, ok1 := str(o, "uuid")
		password, ok2 := str(o, "password")
		t := tlsOf()
		if !ok1 || !ok2 || t == nil {
			return nil
		}
		congestion, _ := str(o, "congestion")
		if !slices.Contains([]string{"bbr", "cubic", "new_reno"}, congestion) {
			congestion = "bbr"
		}
		c.Protocol, c.UUID, c.Password, c.Congestion, c.TLS = "tuic", uuid, password, congestion, t
		return c
	}
	uuid, ok := str(o, "uuid")
	if !ok {
		return nil
	}
	c.Protocol, c.UUID = "vless", uuid
	if r, ok := o["reality"].(map[string]any); ok {
		priv, a := str(r, "privateKey")
		pub, b := str(r, "publicKey")
		short, d := str(r, "shortId")
		name, e := str(r, "serverName")
		dest, f := str(r, "dest")
		if a && b && d && e && f {
			c.Reality = &Reality{PrivateKey: priv, PublicKey: pub, ShortID: short, ServerName: name, Dest: dest}
		}
	}
	return c
}

// ParseTunnelCred is parseTunnelCred (cascade-tunnel.ts:136-152): nil when not whole.
func ParseTunnelCred(raw []byte) *TunnelCred {
	var o map[string]any
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return nil
	}
	end := func(v any) *TunnelEnd {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		priv, a := m["privateKey"].(string)
		pub, b := m["publicKey"].(string)
		if !a || !b {
			return nil
		}
		return &TunnelEnd{PrivateKey: priv, PublicKey: pub}
	}
	from, to := end(o["from"]), end(o["to"])
	ob, ok := o["obfuscation"].(map[string]any)
	if from == nil || to == nil || !ok {
		return nil
	}
	nums := map[string]int64{}
	for _, k := range []string{"jc", "jmin", "jmax", "s1", "s2", "s3", "s4", "h1", "h2", "h3", "h4"} {
		n, ok := ob[k].(float64)
		if !ok {
			return nil
		}
		nums[k] = int64(n)
	}
	return &TunnelCred{From: *from, To: *to, Obfuscation: Obfuscation{
		Jc: nums["jc"], Jmin: nums["jmin"], Jmax: nums["jmax"], S1: nums["s1"], S2: nums["s2"], S3: nums["s3"],
		S4: nums["s4"], H1: nums["h1"], H2: nums["h2"], H3: nums["h3"], H4: nums["h4"],
	}}
}
