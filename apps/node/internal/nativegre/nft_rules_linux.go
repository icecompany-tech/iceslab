package nativegre

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

const (
	nftClockFormat      = "2006-01-02 15:04:05"
	nftTrafficProtocols = "meta l4proto { icmp, tcp, udp }"
)

type nftExpr map[string]any

type nftTerm struct {
	text string
	expr nftExpr
}

type nftRule struct {
	chain string
	terms []nftTerm
}

type nftHook struct {
	name, kind, hook string
	priority         int
}

func nftHooks(side Side) []nftHook {
	hooks := []nftHook{
		{"input", "filter", "input", -10},
		{"output", "filter", "output", -10},
		{"forward", "filter", "forward", -10},
	}
	if side == ExitSide {
		hooks = append(hooks, nftHook{"srcnat", "nat", "postrouting", 90},
			nftHook{"egress", "filter", "postrouting", 300})
	}
	return hooks
}

func nftMatch(text, op string, left nftExpr, right any) nftTerm {
	return nftTerm{text: text, expr: nftExpr{"match": nftExpr{"op": op, "left": left, "right": right}}}
}

func nftPayload(protocol, field string) nftExpr {
	return nftExpr{"payload": nftExpr{"protocol": protocol, "field": field}}
}

func nftMeta(key string) nftExpr { return nftExpr{"meta": nftExpr{"key": key}} }

func nftCT(key string) nftExpr { return nftExpr{"ct": nftExpr{"key": key}} }

func nftVerdict(name string) nftTerm { return nftTerm{text: name, expr: nftExpr{name: nil}} }

func nftIfName(key, name string) nftTerm {
	return nftMatch(key+" "+strconv.Quote(name), "==", nftMeta(key), name)
}

func nftIfIndex(key string, index int) nftTerm {
	decimal := strconv.Itoa(index)
	return nftMatch("meta "+key+" "+decimal, "==", nftMeta(key), decimal)
}

func nftAddr(field string, prefix netip.Prefix) nftTerm {
	return nftMatch("ip "+field+" "+prefix.String(), "==", nftPayload("ip", field), nftPrefix(prefix))
}

func nftPrefix(prefix netip.Prefix) any {
	if prefix.Bits() == 32 {
		return prefix.Addr().String()
	}
	return nftExpr{"prefix": nftExpr{"addr": prefix.Addr().String(), "len": prefix.Bits()}}
}

func nftGate(key string, plan FencePlan, until time.Time) []nftTerm {
	stamp := until.UTC().Format(nftClockFormat)
	return []nftTerm{
		nftIfName(key+"name", plan.Tunnel.Name),
		nftMatch("meta "+key+" @lease", "==", nftMeta(key), "@lease"),
		nftMatch("meta time < "+strconv.Quote(stamp), "<", nftMeta("time"), stamp),
	}
}

func nftTraffic(reply bool) []nftTerm {
	direction := nftMatch("ct direction original", "==", nftCT("direction"), 0)
	state := nftMatch("ct state { new, established, related }", "==", nftCT("state"), nftExpr{"set": []int{2, 4, 8}})
	if reply {
		direction = nftMatch("ct direction reply", "==", nftCT("direction"), 1)
		state = nftMatch("ct state { established, related }", "==", nftCT("state"), nftExpr{"set": []int{2, 4}})
	}
	return []nftTerm{direction, state,
		nftMatch(nftTrafficProtocols, "==", nftMeta("l4proto"), nftExpr{"set": []int{1, 6, 17}})}
}

func nftClamp(terms []nftTerm, maxMSS int) []nftTerm {
	value := strconv.Itoa(maxMSS)
	option := nftExpr{"tcp option": nftExpr{"name": "maxseg", "field": "size"}}
	onlyTCP := make([]nftTerm, 0, len(terms))
	for _, term := range terms {
		if term.text != nftTrafficProtocols {
			onlyTCP = append(onlyTCP, term)
		}
	}
	return nftJoin(onlyTCP, []nftTerm{
		nftMatch("tcp flags & syn == syn", "==", nftExpr{"&": []any{nftPayload("tcp", "flags"), 2}}, 2),
		nftMatch("tcp option maxseg size > "+value, ">", option, maxMSS),
		{text: "tcp option maxseg size set " + value, expr: nftExpr{"mangle": nftExpr{"key": option, "value": maxMSS}}},
	})
}

func nftJoin(groups ...[]nftTerm) []nftTerm {
	var terms []nftTerm
	for _, group := range groups {
		terms = append(terms, group...)
	}
	return terms
}

func nftAllow(rules []nftRule, chain string, mss int, terms []nftTerm) []nftRule {
	return append(rules, nftRule{chain, nftClamp(terms, mss)}, nftRule{chain, nftJoin(terms, []nftTerm{nftVerdict("accept")})})
}

func nftEntryAllow(rules []nftRule, p FencePlan, policy PacketPolicy, cutoff time.Time) []nftRule {
	outHook, inHook := "forward", "forward"
	var ingress, returnPath []nftTerm
	if policy.Origin.Local {
		outHook, inHook = "output", "input"
	} else {
		ingress = []nftTerm{nftIfIndex("iif", policy.Origin.Interface)}
		returnPath = []nftTerm{nftIfIndex("oif", policy.Origin.Interface)}
	}
	rules = nftAllow(rules, outHook, p.TCPMSS, nftJoin([]nftTerm{nftAddr("saddr", policy.Source)}, ingress,
		nftGate("oif", p, cutoff), nftTraffic(false)))
	return nftAllow(rules, inHook, p.TCPMSS, nftJoin([]nftTerm{nftAddr("daddr", policy.Source)}, returnPath,
		nftGate("iif", p, cutoff), nftTraffic(true)))
}

func nftExitAllow(rules []nftRule, p FencePlan, policy PacketPolicy, cutoff time.Time) []nftRule {
	snat := nftMatch("ct status snat", "in", nftCT("status"), 16)
	out := nftJoin([]nftTerm{nftAddr("saddr", policy.Source), nftIfIndex("oif", p.ExitUplink)},
		nftGate("iif", p, cutoff), nftTraffic(false))
	in := nftJoin([]nftTerm{nftAddr("daddr", policy.Source), nftIfIndex("iif", p.ExitUplink), snat},
		nftGate("oif", p, cutoff), nftTraffic(true))
	rules = nftAllow(rules, "forward", p.TCPMSS, out)
	rules = nftAllow(rules, "forward", p.TCPMSS, in)
	address := policy.SNAT.String()
	translate := nftTerm{text: "snat ip to " + address, expr: nftExpr{"snat": nftExpr{"family": "ip", "addr": address}}}
	rules = append(rules, nftRule{"srcnat", nftJoin(out, []nftTerm{translate})})
	// Verify the actual mapping after SNAT. This also covers existing
	// conntrack entries that acquired a different mapping before activation.
	source := nftMatch("ct original ip saddr "+policy.Source.String(), "==",
		nftExpr{"ct": nftExpr{"key": "ip saddr", "dir": "original"}}, nftPrefix(policy.Source))
	verify := nftJoin([]nftTerm{source, nftAddr("saddr", netip.PrefixFrom(policy.SNAT, 32)),
		nftIfIndex("oif", p.ExitUplink), snat}, nftGate("iif", p, cutoff), nftTraffic(false),
		[]nftTerm{nftVerdict("accept")})
	return append(rules, nftRule{"egress", verify})
}

func nftFenceRules(p FencePlan, cutoff time.Time) []nftRule {
	var rules []nftRule
	if !cutoff.IsZero() {
		for _, policy := range p.Policies {
			if p.Side == EntrySide {
				rules = nftEntryAllow(rules, p, policy, cutoff)
			} else {
				rules = nftExitAllow(rules, p, policy, cutoff)
			}
		}
	}
	drop := nftVerdict("drop")
	for _, policy := range p.Policies {
		// Owned source space stays fenced even when a route or interface has
		// disappeared. No established shortcut precedes these rules.
		rules = append(rules,
			nftRule{"output", []nftTerm{nftAddr("saddr", policy.Source), drop}},
			nftRule{"forward", []nftTerm{nftAddr("saddr", policy.Source), drop}},
			nftRule{"forward", []nftTerm{nftAddr("daddr", policy.Source), drop}},
			nftRule{"input", []nftTerm{nftAddr("daddr", policy.Source), drop}})
	}
	tunnelIn, tunnelOut := nftIfName("iifname", p.Tunnel.Name), nftIfName("oifname", p.Tunnel.Name)
	rules = append(rules,
		nftRule{"input", []nftTerm{tunnelIn, drop}}, nftRule{"output", []nftTerm{tunnelOut, drop}},
		nftRule{"forward", []nftTerm{tunnelIn, drop}}, nftRule{"forward", []nftTerm{tunnelOut, drop}})
	if p.Side == ExitSide {
		if !cutoff.IsZero() {
			// Linux can retain the tunnel ingress index when the encapsulated
			// reply traverses postrouting again. Only permit the outer GRE
			// packet on the approved underlay while this tunnel is leased.
			tun := p.Tunnel
			outer := nftJoin(nftGate("iif", p, cutoff), []nftTerm{
				nftIfIndex("oif", tun.UnderlayIndex),
				nftAddr("saddr", netip.PrefixFrom(tun.LocalOuter, 32)),
				nftAddr("daddr", netip.PrefixFrom(tun.RemoteOuter, 32)),
				nftMatch("ip protocol 47", "==", nftPayload("ip", "protocol"), 47),
				nftVerdict("accept"),
			})
			rules = append(rules, nftRule{"egress", outer})
		}
		rules = append(rules, nftRule{"egress", []nftTerm{tunnelIn, drop}})
	}
	return rules
}

func (r nftRule) line(table, tag string) string {
	var line strings.Builder
	fmt.Fprintf(&line, "add rule inet %s %s", table, r.chain)
	for _, term := range r.terms {
		fmt.Fprintf(&line, " %s", term.text)
	}
	fmt.Fprintf(&line, " comment %q\n", tag)
	return line.String()
}
