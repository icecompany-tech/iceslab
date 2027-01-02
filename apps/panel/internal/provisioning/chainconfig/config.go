package chainconfig

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

// Obj is a JSON object of the config.
type Obj = map[string]any

// Constants of chain.config.ts, chain.ports.ts, link-tls.ts and dial-family.ts.
const (
	ProbeURL       = "https://www.gstatic.com/generate_204"
	ProbeInterval  = "1m"
	ProbeTolerance = 50
	socksBase      = 26000
	tproxyPort     = 25000
	tproxyInTag    = "in-tproxy"
	autoTag        = 0
	linkTLSName    = linkmaterial.TLSName
	legDNSTag      = "leg-dns"
	warpPublicKey  = "bmXOC+F1FxEMF9dyiK2H5/1SUtzH0JuVo51h2wPfgyo="
	warpEndpoint   = "162.159.192.1:2408"
	warpMTU        = 1280
	visionFlow     = "xtls-rprx-vision"
	legFingerprint = "firefox"
	roleEntry      = "entry"
	roleTransit    = "transit"
	roleExit       = "exit"
)

func outTag(tag int) string        { return "out-d" + strconv.Itoa(tag) }
func socksTag(tag int) string      { return "in-d" + strconv.Itoa(tag) }
func socksUser(ordinal int) string { return "p" + strconv.Itoa(ordinal) }

// LinkUser is the name a link credential carries (chainLinkUser).
func LinkUser(tag int) string { return "lnk-d" + strconv.Itoa(tag) }

func urltest(tag string, over []string) Obj {
	return Obj{"type": "urltest", "tag": tag, "outbounds": over, "url": ProbeURL, "interval": ProbeInterval, "tolerance": ProbeTolerance}
}

// pemLines is PEM as sing-box takes it in a config: trimmed, one string a line.
func pemLines(pem string) []string {
	return regexp.MustCompile(`\r?\n`).Split(strings.TrimSpace(pem), -1)
}

func tlsIn(t *LinkTLS) Obj {
	if t == nil {
		t = &LinkTLS{}
	}
	return Obj{"enabled": true, "server_name": linkTLSName, "certificate": pemLines(t.CertPem), "key": pemLines(t.KeyPem)}
}

func tlsOut(t *LinkTLS) Obj {
	if t == nil {
		t = &LinkTLS{}
	}
	return Obj{"enabled": true, "insecure": false, "server_name": linkTLSName, "certificate": pemLines(t.CertPem)}
}

func legOutbound(tag string, host string, c LinkCred) (Obj, error) {
	switch c.Protocol {
	case "shadowsocks":
		return Obj{"type": "shadowsocks", "tag": tag, "server": host, "server_port": c.Port, "method": c.Method, "password": c.Psk}, nil
	case "hy2":
		return Obj{
			"type": "hysteria2", "tag": tag, "server": host, "server_port": c.Port, "password": c.AuthPassword,
			"obfs": Obj{"type": "salamander", "password": c.ObfsPassword}, "tls": tlsOut(c.TLS),
		}, nil
	case "tuic":
		return Obj{
			"type": "tuic", "tag": tag, "server": host, "server_port": c.Port, "uuid": c.UUID, "password": c.Password,
			"congestion_control": c.Congestion, "tls": tlsOut(c.TLS),
		}, nil
	case "vless":
		out := Obj{"type": "vless", "tag": tag, "server": host, "server_port": c.Port, "uuid": c.UUID}
		if c.TLS != nil {
			out["tls"] = tlsOut(c.TLS)
			return out, nil
		}
		if r := c.Reality; r != nil {
			out["flow"] = visionFlow
			out["tls"] = Obj{
				"enabled": true, "server_name": r.ServerName, "utls": Obj{"enabled": true, "fingerprint": legFingerprint},
				"reality": Obj{"enabled": true, "public_key": r.PublicKey, "short_id": r.ShortID},
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("chain: no outbound renderer for link cell %s", c.Protocol)
}

func linkInbound(leg LegIn, terminal bool) (Obj, error) {
	c := leg.Cred
	if leg.GRE {
		if len(leg.Listen) != 1 || leg.Listen[0] == "" || leg.Listen[0] == "0.0.0.0" || c.Port < 1 || c.Port > 65535 {
			return nil, fmt.Errorf("chain: invalid GRE inbound")
		}
		if !terminal {
			return nil, fmt.Errorf("chain: GRE multi-protocol inbound is terminal-only")
		}
		switch c.Protocol {
		case "shadowsocks":
			serverKey, userKey, err := greServerUser(c)
			if err != nil {
				return nil, fmt.Errorf("chain: invalid GRE SS2022 credential")
			}
			users := make([]any, 0, len(leg.Clients))
			for _, cl := range leg.Clients {
				users = append(users, Obj{"name": LinkUser(cl.Tag), "password": userKey})
			}
			return Obj{"type": "shadowsocks", "tag": "link-in", "listen": leg.Listen[0], "listen_port": c.Port, "method": c.Method, "password": serverKey, "users": users}, nil
		case "vless":
			if c.TLS == nil || c.Reality != nil || c.UUID == "" {
				return nil, fmt.Errorf("chain: GRE VLESS requires pinned TLS and no REALITY")
			}
			users := make([]any, 0, len(leg.Clients))
			for _, cl := range leg.Clients {
				uuid := c.UUID
				if cl.UUID != nil {
					uuid = *cl.UUID
				}
				users = append(users, Obj{"uuid": uuid, "name": LinkUser(cl.Tag)})
			}
			return Obj{"type": "vless", "tag": "link-in", "listen": leg.Listen[0], "listen_port": c.Port, "users": users, "tls": tlsIn(c.TLS)}, nil
		case "hy2":
			if len(leg.Clients) != 1 || c.TLS == nil || c.AuthPassword == "" || c.ObfsPassword == "" {
				return nil, fmt.Errorf("chain: GRE Hysteria 2 requires pinned TLS")
			}
			return Obj{"type": "hysteria2", "tag": "link-in", "listen": leg.Listen[0], "listen_port": c.Port,
				"users": []any{Obj{"name": LinkUser(leg.Clients[0].Tag), "password": c.AuthPassword}},
				"obfs":  Obj{"type": "salamander", "password": c.ObfsPassword}, "tls": tlsIn(c.TLS)}, nil
		case "tuic":
			if len(leg.Clients) != 1 || c.TLS == nil || c.UUID == "" || c.Password == "" {
				return nil, fmt.Errorf("chain: GRE TUIC requires pinned TLS")
			}
			return Obj{"type": "tuic", "tag": "link-in", "listen": leg.Listen[0], "listen_port": c.Port,
				"users":              []any{Obj{"name": LinkUser(leg.Clients[0].Tag), "uuid": c.UUID, "password": c.Password}},
				"congestion_control": c.Congestion, "tls": tlsIn(c.TLS)}, nil
		default:
			return nil, fmt.Errorf("chain: unsupported GRE link protocol %s", c.Protocol)
		}
	}
	switch c.Protocol {
	case "shadowsocks":
		return Obj{"type": "shadowsocks", "tag": "link-in", "listen": "0.0.0.0", "listen_port": c.Port, "method": c.Method, "password": c.Psk}, nil
	case "hy2":
		return Obj{
			"type": "hysteria2", "tag": "link-in", "listen": "0.0.0.0", "listen_port": c.Port,
			"users": []any{Obj{"password": c.AuthPassword}},
			"obfs":  Obj{"type": "salamander", "password": c.ObfsPassword},
			"tls":   tlsIn(c.TLS),
		}, nil
	case "tuic":
		return Obj{
			"type": "tuic", "tag": "link-in", "listen": "0.0.0.0", "listen_port": c.Port,
			"users": []any{Obj{"uuid": c.UUID, "password": c.Password}}, "congestion_control": c.Congestion, "tls": tlsIn(c.TLS),
		}, nil
	case "vless":
		users := make([]any, 0, len(leg.Clients))
		for _, cl := range leg.Clients {
			uuid := c.UUID
			if cl.UUID != nil {
				uuid = *cl.UUID
			}
			u := Obj{"uuid": uuid, "name": LinkUser(cl.Tag)}
			if c.Reality != nil {
				u["flow"] = visionFlow
			}
			users = append(users, u)
		}
		in := Obj{"type": "vless", "tag": "link-in", "listen": "0.0.0.0", "listen_port": c.Port, "users": users}
		if c.TLS != nil {
			if len(leg.Listen) == 1 {
				in["listen"] = leg.Listen[0]
			}
			in["tls"] = tlsIn(c.TLS)
		} else if r := c.Reality; r != nil {
			server, port := splitDest(r.Dest, r.ServerName)
			in["tls"] = Obj{
				"enabled": true, "server_name": r.ServerName,
				"reality": Obj{
					"enabled": true, "handshake": Obj{"server": server, "server_port": port},
					"private_key": r.PrivateKey, "short_id": shortIDs(leg),
				},
			}
		}
		return in, nil
	}
	return nil, fmt.Errorf("chain: no inbound renderer for link cell %s", c.Protocol)
}

func shortIDs(leg LegIn) []string {
	var ids []string
	for _, cl := range leg.Clients {
		if cl.ShortID != nil {
			ids = append(ids, *cl.ShortID)
		}
	}
	if leg.Cred.Reality != nil {
		ids = append(ids, leg.Cred.Reality.ShortID)
	}
	out := []string{}
	for _, s := range ids {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// leadingInt is Number.parseInt(s, 10): the leading digits, false when there are none.
func leadingInt(s string) (int, bool) {
	s = strings.TrimLeft(s, " \t\n\r")
	m := regexp.MustCompile(`^[+-]?\d+`).FindString(s)
	if m == "" {
		return 0, false
	}
	n, err := strconv.Atoi(m)
	return n, err == nil
}

func splitDest(dest, serverName string) (string, int) {
	at := strings.LastIndex(dest, ":")
	if at <= 0 {
		return serverName, 443
	}
	if port, ok := leadingInt(dest[at+1:]); ok && port > 0 {
		return dest[:at], port
	}
	return dest[:at], 443
}

func foreignOutbound(f ForeignOut) Obj {
	c := f.Config
	put := func(o Obj, key string, v any, present bool) {
		if present {
			o[key] = v
		}
	}
	get := func(k string) (any, bool) {
		v, ok := c[k]
		return v, ok
	}
	if f.Type == "socks" {
		o := Obj{"type": "socks", "tag": outTag(f.Tag), "version": "5"}
		v, ok := get("server")
		put(o, "server", v, ok)
		v, ok = get("port")
		put(o, "server_port", v, ok)
		if u, isStr := c["username"].(string); isStr {
			o["username"] = u
			v, ok = get("password")
			put(o, "password", v, ok)
		}
		return o
	}
	o := Obj{"type": "vless", "tag": outTag(f.Tag)}
	for _, kv := range [][2]string{{"server", "server"}, {"server_port", "port"}, {"uuid", "uuid"}} {
		v, ok := get(kv[1])
		put(o, kv[0], v, ok)
	}
	if flow, isStr := c["flow"].(string); isStr {
		o["flow"] = flow
	}
	if sec := c["security"]; sec == "tls" || sec == "reality" {
		reality := sec == "reality"
		t := Obj{"enabled": true}
		if sni, isStr := c["sni"].(string); isStr {
			t["server_name"] = sni
		}
		if alpn, isArr := c["alpn"].([]any); isArr && len(alpn) > 0 {
			t["alpn"] = alpn
		}
		fp, isStr := c["fingerprint"].(string)
		if !isStr && reality {
			fp = legFingerprint
		}
		if fp != "" {
			t["utls"] = Obj{"enabled": true, "fingerprint": fp}
		}
		if reality {
			r := Obj{"enabled": true}
			v, ok := get("realityPublicKey")
			put(r, "public_key", v, ok)
			short, ok := c["realityShortId"]
			if !ok || short == nil {
				short = ""
			}
			r["short_id"] = short
			t["reality"] = r
		}
		o["tls"] = t
	}
	return o
}

func protectionRules(hijackOnlyOn []string) []any {
	hijack := Obj{"protocol": "dns", "action": "hijack-dns"}
	if hijackOnlyOn != nil {
		hijack["inbound"] = hijackOnlyOn
	}
	return []any{
		Obj{"action": "sniff"},
		hijack,
		Obj{"port": []int{25}, "action": "reject", "method": "drop"},
		Obj{"protocol": "bittorrent", "action": "reject", "method": "drop"},
	}
}

func merged(parts ...Obj) Obj {
	out := Obj{}
	for _, p := range parts {
		for k, v := range p {
			out[k] = v
		}
	}
	return out
}

func policyRules(policies []Policy, tproxy *TProxy) []any {
	var rules []any
	for _, p := range policies {
		gates := []Obj{{"auth_user": []string{socksUser(p.Ordinal)}}}
		if tproxy != nil && tproxy.Ordinal == p.Ordinal {
			gates = append(gates, Obj{"inbound": []string{tproxyInTag}})
		}
		for _, gate := range gates {
			if len(p.Block) > 0 {
				rules = append(rules, merged(gate, p.Block, Obj{"action": "reject", "method": "drop"}))
			}
			if p.BlockIP != nil || p.DirectIP != nil {
				rules = append(rules, merged(gate, Obj{"action": "resolve"}))
			}
			if p.BlockIP != nil {
				rules = append(rules, merged(gate, p.BlockIP, Obj{"action": "reject", "method": "drop"}))
			}
			if len(p.Direct) > 0 {
				rules = append(rules, merged(gate, p.Direct, Obj{"action": "route", "outbound": "direct"}))
			}
			if p.DirectIP != nil {
				rules = append(rules, merged(gate, p.DirectIP, Obj{"action": "route", "outbound": "direct"}))
			}
		}
	}
	return rules
}

// ipFamily is net.isIP: 4, 6 or 0.
func ipFamily(s string) int {
	ip := net.ParseIP(s)
	switch {
	case ip == nil:
		return 0
	case strings.Contains(s, ":"):
		return 6
	}
	return 4
}

// DialFamily is dialFamilyOf (dial-family.ts): the family to pin a leg out of
// selfHost to peerHost to, 0 for none.
func DialFamily(selfHost, peerHost string) int {
	if selfHost == "" || ipFamily(peerHost) != 0 {
		return 0
	}
	return ipFamily(selfHost)
}

func warpEndpointOf(w *Warp) Obj {
	ep := w.Endpoint
	if ep == "" {
		ep = warpEndpoint
	}
	at := strings.LastIndex(ep, ":")
	host, port := ep, 2408
	if at > 0 {
		host = regexp.MustCompile(`^\[|\]$`).ReplaceAllString(ep[:at], "")
		if n, ok := leadingInt(ep[at+1:]); ok && n != 0 {
			port = n
		}
	}
	mtu := w.MTU
	if mtu == 0 {
		mtu = warpMTU
	}
	addresses := make([]string, 0, len(w.Address))
	for _, a := range w.Address {
		switch {
		case strings.Contains(a, "/"):
			addresses = append(addresses, a)
		case strings.Contains(a, ":"):
			addresses = append(addresses, a+"/128")
		default:
			addresses = append(addresses, a+"/32")
		}
	}
	pub := w.PublicKey
	if pub == "" {
		pub = warpPublicKey
	}
	peer := Obj{"address": host, "port": port, "public_key": pub, "allowed_ips": []string{"0.0.0.0/0", "::/0"}}
	if len(w.Reserved) == 3 {
		peer["reserved"] = w.Reserved
	}
	return Obj{"type": "wireguard", "tag": "warp", "system": false, "mtu": mtu, "address": addresses, "private_key": w.PrivateKey, "peers": []any{peer}}
}

// Render is renderChainConfig (chain.config.ts:642-865).
func Render(in Input) (Obj, error) {
	inbounds, outbounds := []any{}, []any{}
	isEntry := in.Role == roleEntry
	var policies []Policy
	var tproxy *TProxy
	if isEntry {
		policies, tproxy = in.Policies, in.TProxy
	}
	var hijackOn []string
	if tproxy != nil {
		hijackOn = []string{}
		for _, t := range in.DirectionTags {
			hijackOn = append(hijackOn, socksTag(t))
		}
	}
	rules := append(protectionRules(hijackOn), policyRules(policies, tproxy)...)
	var exitPolicy *ExitPolicy
	if in.Role == roleExit {
		exitPolicy = in.ExitPolicy
	}
	if exitPolicy != nil {
		for _, r := range exitPolicy.Rules {
			rules = append(rules, r)
		}
	}

	switch {
	case isEntry:
		ordinals := []int{0}
		for _, p := range policies {
			ordinals = append(ordinals, p.Ordinal)
		}
		var users []any
		var seen []int
		for _, o := range ordinals {
			if !slices.Contains(seen, o) {
				seen = append(seen, o)
				users = append(users, Obj{"username": socksUser(o), "password": in.SocksPassword})
			}
		}
		for _, tag := range in.DirectionTags {
			inbounds = append(inbounds, Obj{"type": "socks", "tag": socksTag(tag), "listen": "127.0.0.1", "listen_port": socksBase + tag, "users": users})
		}
		if tproxy != nil {
			inbounds = append(inbounds, Obj{"type": "tproxy", "tag": tproxyInTag, "listen": "127.0.0.1", "listen_port": tproxyPort})
		}
	case in.In != nil:
		base, err := linkInbound(*in.In, in.Role == roleExit)
		if err != nil {
			return nil, err
		}
		addrs := in.In.Listen
		if len(addrs) == 0 {
			addrs = []string{"0.0.0.0"}
		}
		for i, listen := range addrs {
			if i == 0 && listen == "0.0.0.0" {
				inbounds = append(inbounds, base)
				continue
			}
			tag := "link-in"
			if i > 0 {
				tag = "link-in-" + strconv.Itoa(i)
			}
			inbounds = append(inbounds, merged(base, Obj{"tag": tag, "listen": listen}))
		}
	}

	byDirection := map[int][]LegOut{}
	var order []int
	for _, leg := range in.Out {
		if _, ok := byDirection[leg.Tag]; !ok {
			order = append(order, leg.Tag)
		}
		byDirection[leg.Tag] = append(byDirection[leg.Tag], leg)
	}
	legDNS := false
	renderLeg := func(tag string, leg LegOut) (Obj, error) {
		o, err := legOutbound(tag, leg.Host, leg.Cred)
		if err != nil {
			return nil, err
		}
		if leg.Via != "" {
			o["bind_interface"] = leg.Via
			if leg.Source != "" {
				o["inet4_bind_address"] = leg.Source
			}
			return o, nil
		}
		family := DialFamily(in.SelfHost, leg.Host)
		if family == 0 {
			return o, nil
		}
		legDNS = true
		strategy := "ipv4_only"
		if family == 6 {
			strategy = "ipv6_only"
		}
		o["domain_resolver"] = Obj{"server": legDNSTag, "strategy": strategy}
		return o, nil
	}
	sort.Ints(order)
	var withLegs []int
	for _, tag := range order {
		legs := byDirection[tag]
		withLegs = append(withLegs, tag)
		if len(legs) == 1 {
			o, err := renderLeg(outTag(tag), legs[0])
			if err != nil {
				return nil, err
			}
			outbounds = append(outbounds, o)
			continue
		}
		var legTags []string
		for i, leg := range legs {
			lt := outTag(tag) + "-" + strconv.Itoa(i)
			legTags = append(legTags, lt)
			o, err := renderLeg(lt, leg)
			if err != nil {
				return nil, err
			}
			outbounds = append(outbounds, o)
		}
		outbounds = append(outbounds, urltest(outTag(tag), legTags))
	}
	foreign := slices.Clone(in.Foreign)
	sort.SliceStable(foreign, func(i, j int) bool { return foreign[i].Tag < foreign[j].Tag })
	for _, f := range foreign {
		if _, has := byDirection[f.Tag]; has {
			continue
		}
		outbounds = append(outbounds, foreignOutbound(f))
		withLegs = append(withLegs, f.Tag)
	}
	sort.Ints(withLegs)

	_, autoHasLegs := byDirection[autoTag]
	if in.Role == roleEntry && slices.Contains(in.DirectionTags, autoTag) && !autoHasLegs && len(withLegs) > 0 {
		over := make([]string, 0, len(withLegs))
		for _, t := range withLegs {
			over = append(over, outTag(t))
		}
		outbounds = append(outbounds, urltest(outTag(autoTag), over))
	}
	if !in.GRE || in.Role == roleExit {
		outbounds = append(outbounds, Obj{"type": "direct", "tag": "direct"})
	}
	hasOut := func(tag string) bool {
		for _, o := range outbounds {
			if o.(Obj)["tag"] == tag {
				return true
			}
		}
		return false
	}

	distinct := map[int]bool{}
	for _, l := range in.Out {
		distinct[l.Tag] = true
	}
	for _, f := range in.Foreign {
		distinct[f.Tag] = true
	}
	switch {
	case in.Role == roleEntry:
		for _, tag := range in.DirectionTags {
			if hasOut(outTag(tag)) {
				rules = append(rules, Obj{"inbound": []string{socksTag(tag)}, "action": "route", "outbound": outTag(tag)})
			}
		}
		if tproxy != nil && hasOut(outTag(autoTag)) {
			rules = append(rules, Obj{"inbound": []string{tproxyInTag}, "action": "route", "outbound": outTag(autoTag)})
		}
	case in.Role == roleTransit && in.In != nil && in.In.Cred.Protocol != "vless" && len(distinct) > 1:
		rules = append(rules, Obj{"network": []string{"tcp", "udp"}, "action": "reject", "method": "drop"})
	case in.Role == roleTransit && in.In != nil && in.In.Cred.Protocol == "vless":
		for _, cl := range in.In.Clients {
			found := false
			for _, l := range in.Out {
				found = found || l.Tag == cl.Tag
			}
			for _, f := range in.Foreign {
				found = found || f.Tag == cl.Tag
			}
			if found {
				rules = append(rules, Obj{"auth_user": []string{LinkUser(cl.Tag)}, "action": "route", "outbound": outTag(cl.Tag)})
			}
		}
	}

	var ruleSets []RuleSet
	if (isEntry && len(policies) > 0) || (exitPolicy != nil && len(exitPolicy.Rules) > 0) {
		ruleSets = in.RuleSets
	}
	if in.GRE {
		if (in.Role == roleEntry && (len(in.Policies) > 0 || in.TProxy != nil || len(in.Foreign) > 0)) ||
			(in.Role == roleExit && exitPolicy != nil && len(exitPolicy.Rules) > 0) {
			return nil, fmt.Errorf("chain: GRE drawing does not support policy or foreign route rules")
		}
		if in.Role != roleExit {
			if len(in.Out) != 1 || in.Out[0].Via == "" || in.Out[0].Source == "" {
				return nil, fmt.Errorf("chain: GRE drawing requires one bound leg")
			}
			if err := validateGRELinkCred(in.Out[0].Cred); err != nil {
				return nil, err
			}
			rules = nil
		}
	}
	route := Obj{}
	if !in.GRE {
		route["rules"] = rules
	}
	if in.GRE && in.Role != roleExit {
		route["final"] = outTag(in.Out[0].Tag)
	} else if in.GRE && in.Role == roleExit {
		route["final"] = "direct"
	} else if exitPolicy != nil {
		route["final"] = "direct"
	}
	if len(ruleSets) > 0 {
		list := make([]any, 0, len(ruleSets))
		for _, r := range ruleSets {
			list = append(list, Obj{"type": "local", "tag": r.Tag, "format": "source", "path": r.Path})
		}
		route["rule_set"] = list
	}
	out := Obj{"log": Obj{"level": "warn"}, "inbounds": inbounds, "outbounds": outbounds, "route": route}
	if legDNS {
		out["dns"] = Obj{"servers": []any{Obj{"type": "local", "tag": legDNSTag}}}
	}
	if exitPolicy != nil && exitPolicy.Warp != nil {
		out["endpoints"] = []any{warpEndpointOf(exitPolicy.Warp)}
	}
	return out, nil
}
