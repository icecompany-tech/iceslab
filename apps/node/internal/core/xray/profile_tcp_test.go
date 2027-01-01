package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestProfileTCPWithdrawal(t *testing.T) {
	a := &Adapter{}
	const dest = "cascade-link-out-chain-d2-p23"
	config := func(users []string) []byte {
		return tcpJSON(map[string]any{
			"inbounds": []any{}, "routing": map[string]any{"rules": []any{map[string]any{"type": "field", "user": users, "vlessRoute": "5889", "outboundTag": dest}, map[string]any{"type": "field", "user": []string{"alice"}, "vlessRoute": "5890", "outboundTag": dest}}},
			"outbounds": []any{map[string]any{"tag": dest, "protocol": "socks", "settings": map[string]any{"servers": []any{map[string]any{"address": "127.0.0.1", "port": 26002, "users": []any{map[string]any{"user": "p23", "pass": "fixture"}}}}}}}})
	}
	raw := config([]string{"alice", "bob"})
	before, paths, err := a.profileTCPConfig(raw, nil)
	if err != nil || len(paths) != 3 {
		t.Fatal("wrong initial paths")
	}
	defer paths.retireExcept(nil)
	same, replay, e := a.profileTCPConfig(raw, paths)
	defer replay.retireExcept(nil)
	if e != nil || !bytes.Equal(same, before) {
		t.Fatal("changed replay")
	}
	after, kept, e := a.profileTCPConfig(config([]string{"bob"}), paths)
	defer kept.retireExcept(nil)
	if e != nil || len(kept) != 2 {
		t.Fatal("wrong survivors")
	}
	var c struct {
		Routing struct {
			Rules []struct {
				OutboundTag, Network string
				User                 []string
			}
		}
	}
	if json.Unmarshal(before, &c) != nil || len(c.Routing.Rules) != 4 {
		t.Fatal("rule expansion")
	}
	r := c.Routing.Rules
	if r[0].OutboundTag != dest || r[1].Network != "" || len(r[1].User) != 1 || r[1].User[0] != "alice" || paths[r[1].OutboundTag] == nil || kept[r[1].OutboundTag] != nil {
		t.Fatal("changed scope or UDP")
	}
	for _, i := range []int{2, 3} {
		if kept[r[i].OutboundTag] == nil || kept[r[i].OutboundTag].profileTCP != paths[r[i].OutboundTag].profileTCP {
			t.Fatal("neighbor or other source route moved")
		}
	}
	routing, add, remove := profileChanges(before, after, paths, kept)
	if routing == nil || len(add) != 0 || len(remove) != 1 {
		t.Fatal("expected single transport removal")
	}
	for _, bad := range [][]byte{bytes.ReplaceAll(raw, []byte("127.0.0.1"), []byte("192.0.2.1")), bytes.ReplaceAll(raw, []byte("26002"), []byte("26001")), config(nil)} {
		if _, n, e := a.profileTCPConfig(bad, paths); e == nil {
			n.retireExcept(paths)
			t.Fatal("accepted invalid handoff")
		}
	}
	badRun := func(context.Context, string, ...string) ([]byte, error) {
		return []byte("removing: unknown\n{}\n"), nil
	}
	if changeProfileCopies(t.Context(), badRun, "stub", "local", "rmo", remove) {
		t.Fatal("accepted false CLI success")
	}
}

func TestProfileTCPNativeRouting(t *testing.T) {
	a := &Adapter{}
	render := func(active bool) []byte {
		var rules []any
		for _, exit := range []string{"direct", "warp"} {
			route := ""
			if active {
				route = "5890"
			}
			rules = append(rules, map[string]any{"type": "field", "outboundTag": exit, "vlessRoute": route, "user": []string{"alice"}})
		}
		return tcpJSON(map[string]any{
			"routing": map[string]any{"rules": rules}, "inbounds": []any{},
			"outbounds": []any{map[string]any{"tag": "direct"}, map[string]any{"tag": "warp"}, map[string]any{"tag": "cascade-link-out-chain-d2-p23"}},
		})
	}
	first, paths, err := a.profileTCPConfig(render(true), nil)
	defer paths.retireExcept(nil)
	if err != nil || len(paths) != 2 || len(a.profileHops) != 3 {
		t.Fatal("missing native profile")
	}
	d, w := a.profileHops["direct"], a.profileHops["warp"]
	if d.address == w.address || d.credential == w.credential || d.credential == "" || w.credential == "" {
		t.Fatal("shared native credential")
	}
	closed, next, err := a.profileTCPConfig(render(false), paths)
	defer next.retireExcept(nil)
	if err != nil || len(next) != 0 {
		t.Fatal("untagged rule was captured")
	}
	for _, step := range []struct {
		raw           []byte
		first, second string
	}{{first, "direct", "warp"}, {closed, "blocked", "blocked"}} {
		var doc struct {
			Routing struct {
				Rules []struct {
					InboundTag  []string
					OutboundTag string
				}
			}
		}
		if json.Unmarshal(step.raw, &doc) != nil || len(doc.Routing.Rules) < 2 {
			t.Fatal("native rules absent")
		}
		r := doc.Routing.Rules
		if len(r[0].InboundTag) != 1 || len(r[1].InboundTag) != 1 || r[0].OutboundTag != step.first || r[1].OutboundTag != step.second {
			t.Fatal("wrong native dispatch")
		}
	}
	proof, err := entryRouterHash(closed)
	if err != nil {
		t.Fatal(err)
	}
	other, err := entryRouterHash(bytes.Replace(closed, []byte(d.credential), []byte(w.credential), 1))
	if err != nil || other == proof {
		t.Fatal("private inbound not attested")
	}
	routing, add, remove := profileChanges(first, closed, paths, next)
	if routing == nil || len(add) != 0 || len(remove) != 2 {
		t.Fatal("native live transition unavailable")
	}
}

func TestProfileTCPPartialDeny(t *testing.T) {
	a := &Adapter{}
	config := func(denied string) []byte {
		var rules []any
		if denied != "" {
			rules = append(rules, map[string]any{"type": "field", "user": []string{denied}, "vlessRoute": "5890", "ip": []string{"192.0.2.1/32"}, "outboundTag": "blocked"})
		}
		rules = append(rules, map[string]any{"type": "field", "user": []string{"a", "b"}, "vlessRoute": "5890", "network": "tcp", "outboundTag": "direct"})
		return tcpJSON(map[string]any{"inbounds": []any{}, "routing": map[string]any{"rules": rules}, "outbounds": []any{map[string]any{"tag": "direct"}, map[string]any{"tag": "cascade-link-out-chain-d2-p23"}}})
	}
	before, paths, err := a.profileTCPConfig(config(""), nil)
	defer paths.retireExcept(nil)
	if err != nil || len(paths) != 2 {
		t.Fatal("setup")
	}
	var doc struct {
		Routing struct {
			Rules []struct {
				OutboundTag string
				User        []string
			}
		}
	}
	if json.Unmarshal(before, &doc) != nil || len(doc.Routing.Rules) != 4 {
		t.Fatal("setup rules")
	}
	old := doc.Routing.Rules[2].OutboundTag
	neighbor := doc.Routing.Rules[3].OutboundTag
	for _, deny := range []string{"a", "other"} {
		_, next, err := a.profileTCPConfig(config(deny), paths)
		defer next.retireExcept(paths)
		if err != nil || len(next) != 2 || next[neighbor] == nil || paths[neighbor].profileTCP != next[neighbor].profileTCP || (next[old] != nil) != (deny != "a") {
			t.Fatal("prior denial did not isolate the affected stream")
		}
	}
}

// The same grant must own the TCP and UDP commands; a bare UDP rule
// to the original exit would outlive a successful removal by the live API.
func TestProfileTCPDatagramScope(t *testing.T) {
	const exit = "cascade-link-out-chain-d2-p23"
	a := &Adapter{}
	draw := func(network string, deny bool) []byte {
		rules := []any{}
		if deny {
			rules = append(rules, map[string]any{"type": "field", "network": "udp", "user": []string{"a"}, "vlessRoute": "5890", "port": 19443, "outboundTag": "blocked"})
		}
		for _, target := range []string{exit, "direct", "warp"} {
			rule := map[string]any{"type": "field", "user": []string{"a", "b"}, "vlessRoute": "5890", "outboundTag": target}
			if network != "" {
				rule["network"] = network
			}
			rules = append(rules, rule)
		}
		rules = append(rules, map[string]any{"type": "field", "user": []string{"b"}, "vlessRoute": "2", "network": "udp", "outboundTag": "direct"})
		return tcpJSON(map[string]any{"routing": map[string]any{"rules": rules}, "inbounds": []any{}, "outbounds": []any{map[string]any{"tag": "direct"}, map[string]any{"tag": "warp"}, map[string]any{"tag": exit, "protocol": "socks", "settings": map[string]any{"servers": []any{map[string]any{"address": "127.0.0.1", "port": 26002, "users": []any{map[string]any{"user": "p23", "pass": "fixture"}}}}}}}})
	}
	for _, network := range []string{"udp", "tcp,udp", "udp,tcp", ""} {
		before, paths, err := a.profileTCPConfig(draw(network, false), nil)
		defer paths.retireExcept(nil)
		if err != nil || len(paths) != 7 {
			t.Fatalf("missing grant isolation network=%q paths=%d", network, len(paths))
		}
		var doc struct {
			Routing struct {
				Rules []struct {
					User                             []string
					VlessRoute, OutboundTag, Network string
				}
			}
		}
		if json.Unmarshal(before, &doc) != nil {
			t.Fatal("invalid render")
		}
		protected := map[string]bool{}
		ordinary := false
		for _, r := range doc.Routing.Rules {
			if r.VlessRoute == "2" {
				ordinary = paths[r.OutboundTag] != nil && paths[r.OutboundTag].owner == "b" && r.Network == "udp"
			}
			if r.VlessRoute != "5890" {
				continue
			}
			p := paths[r.OutboundTag]
			if p == nil || len(r.User) != 1 || p.owner != r.User[0] || r.Network != network {
				t.Fatal("unmanaged or widened grant")
			}
			protected[r.OutboundTag] = true
		}
		if !ordinary || len(protected) != 6 {
			t.Fatal("lost ordinary or profile rule")
		}
		after, next, e := a.profileTCPConfig(draw(network, true), paths)
		defer next.retireExcept(paths)
		if e != nil || len(next) != 7 {
			t.Fatal("failed UDP restriction")
		}
		for k, p := range paths {
			if (next[k] != nil && next[k].profileTCP == p.profileTCP) != (p.owner == "b") {
				t.Fatal("prior UDP denial did not isolate affected sessions")
			}
		}
		routing, added, removed := profileChanges(before, after, paths, next)
		if routing == nil || len(added) != 3 || len(removed) != 3 {
			t.Fatal("UDP update would restart the neighbor")
		}
	}
}

func TestProfileTCPLegacyClosure(t *testing.T) {
	const raw = `{"routing":{"rules":[{"type":"field","outboundTag":"cascade-link-out-chain-d1","vlessRoute":"1"}]}}`
	const closed = `{"routing":{"rules":[{"type":"field","outboundTag":"blocked","vlessRoute":"1"}]}}`
	if _, ok := routingOnlyChange([]byte(raw), []byte(closed)); ok {
		t.Fatal("an unowned legacy stream would outlive the ACL")
	}
}

func TestProfileTCPRestrictionCycle(t *testing.T) {
	a := &Adapter{}
	config := func(deny bool) []byte {
		var rules []any
		if deny {
			rules = append(rules, map[string]any{"type": "field", "outboundTag": "blocked", "vlessRoute": "2", "user": []string{"alice"}, "domain": []string{"domain:test"}})
		}
		rules = append(rules, map[string]any{"type": "field", "outboundTag": "direct", "vlessRoute": "2", "user": []string{"alice"}, "network": "udp"})
		return tcpJSON(map[string]any{"inbounds": []any{}, "routing": map[string]any{"rules": rules}, "outbounds": []any{map[string]any{"tag": "direct"}, map[string]any{"tag": "cascade-link-out-chain-d2"}}})
	}
	_, tight, err := a.profileTCPConfig(config(true), nil)
	defer tight.retireExcept(nil)
	if err != nil || len(tight) != 1 {
		t.Fatal("initial restriction")
	}
	_, loose, err := a.profileTCPConfig(config(false), tight)
	defer loose.retireExcept(tight)
	if err != nil || len(loose) != 1 {
		t.Fatal("removing restriction")
	}
	_, rollback, err := a.profileTCPConfig(config(true), tight)
	defer rollback.retireExcept(tight)
	if err != nil || len(rollback) != 1 {
		t.Fatal("prior comparison mutated before commit")
	}
	_, again, err := a.profileTCPConfig(config(true), loose)
	defer again.retireExcept(loose)
	if err != nil || len(again) != 1 {
		t.Fatal("restoring restriction")
	}
	for tag, old := range tight {
		if loose[tag] == nil || loose[tag].profileTCP != old.profileTCP || rollback[tag] == nil || rollback[tag].profileTCP != old.profileTCP {
			t.Fatal("survivor reconnected")
		}
		if again[tag] != nil {
			t.Fatal("stale access after restoring predicate")
		}
	}
}

func TestProfileTCPMixedLinks(t *testing.T) {
	const plain = "cascade-link-out-chain-d1"
	const special = "cascade-link-out-chain-d2-p23"
	rules := []any{map[string]any{"type": "field", "vlessRoute": "1", "outboundTag": plain, "user": []string{"a"}}, map[string]any{"type": "field", "vlessRoute": "5890", "outboundTag": special, "user": []string{"b"}}}
	vless := map[string]any{"tag": plain, "protocol": "vless"}
	socks := map[string]any{"tag": special, "protocol": "socks", "settings": map[string]any{"servers": []any{map[string]any{"address": "127.0.0.1", "port": 26002, "users": []any{map[string]any{"user": "p23", "pass": "fixture"}}}}}}
	config := func(out ...any) []byte {
		return tcpJSON(map[string]any{"routing": map[string]any{"rules": rules}, "inbounds": []any{}, "outbounds": out})
	}
	a := &Adapter{}
	raw, paths, err := a.profileTCPConfig(config(vless, socks), nil)
	defer paths.retireExcept(nil)
	if err != nil || len(paths) != 1 {
		t.Fatal("mixed VLESS and SOCKS handover failed")
	}
	var doc struct {
		Routing struct {
			Rules []struct{ OutboundTag, VlessRoute string }
		}
	}
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatal("mixed render")
	}
	var ordinary, guarded bool
	for _, r := range doc.Routing.Rules {
		switch r.VlessRoute {
		case "1":
			ordinary = r.OutboundTag == plain
		case "5890":
			guarded = paths[r.OutboundTag] != nil && paths[r.OutboundTag].owner == "b"
		}
	}
	if !ordinary || !guarded {
		t.Fatal("wrong transport ownership")
	}
	if _, bad, err := a.profileTCPConfig(config(vless, socks, map[string]any{"tag": plain, "protocol": "socks"}), paths); err == nil {
		bad.retireExcept(paths)
		t.Fatal("ambiguous transport")
	}
}

func TestProfileTCPPlainDestinations(t *testing.T) {
	a := &Adapter{}
	const tag = "cascade-link-out-chain-d2"
	render := func(match string) []byte {
		var rules []any
		if match != "" {
			deny := map[string]any{"type": "field", "vlessRoute": "2", "user": []string{"a"}, "outboundTag": "blocked"}
			if match == "name" {
				deny["domain"] = []string{"domain:test"}
			} else {
				deny["ip"] = []string{"127.0.0.1/32"}
			}
			rules = append(rules, deny)
		}
		rules = append(rules, map[string]any{"type": "field", "vlessRoute": "2", "user": []string{"a", "b"}, "network": "udp", "outboundTag": tag})
		server := map[string]any{"address": "127.0.0.1", "port": 26002, "users": []any{map[string]any{"user": "p0", "pass": "fixture"}}}
		out := map[string]any{"tag": tag, "protocol": "socks", "settings": map[string]any{"servers": []any{server}}}
		return tcpJSON(map[string]any{"inbounds": []any{}, "routing": map[string]any{"rules": rules}, "outbounds": []any{out}})
	}
	raw, paths, e := a.profileTCPConfig(render(""), nil)
	defer paths.retireExcept(nil)
	var doc struct {
		Routing struct {
			Rules []struct {
				User, Domain                     []string
				OutboundTag, Network, VlessRoute string
			}
		}
	}
	if e != nil || len(paths) != 4 || json.Unmarshal(raw, &doc) != nil || len(doc.Routing.Rules) != 5 {
		t.Fatal("expected one dispatch and two pairs")
	}
	seen := map[string]bool{}
	for i, r := range doc.Routing.Rules[1:] {
		p := paths[r.OutboundTag]
		if p == nil || seen[r.OutboundTag] || r.Network != "udp" || r.VlessRoute != "2" || len(r.User) != 1 || p.owner != r.User[0] || p.owner != []string{"a", "b"}[i%2] {
			t.Fatal("widened scope or shared listener")
		}
		seen[r.OutboundTag] = true
		if i < 2 && (len(r.Domain) != 1 || r.Domain[0] != "regexp:(?s).") || i >= 2 && r.Domain != nil {
			t.Fatal("hostname must be tested before fallback")
		}
	}
	for _, match := range []string{"name", "address"} {
		_, next, e := a.profileTCPConfig(render(match), paths)
		defer next.retireExcept(paths)
		if e != nil || len(next) != 4 {
			t.Fatal("restriction failed")
		}
		for i, r := range doc.Routing.Rules[1:] {
			p := paths[r.OutboundTag]
			n := next[r.OutboundTag]
			want := p.owner == "b" || match == "name" && i >= 2
			if (n != nil && n.profileTCP == p.profileTCP) != want {
				t.Fatalf("wrong retention %s at %d", match, i)
			}
		}
	}
}

func TestProfileTCPHeldConnections(t *testing.T) {
	l, e := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	old := profilePaths{}
	defer old.retireExcept(nil)
	var clients, servers []net.Conn
	for _, id := range []string{"a", "b"} {
		p, e := newProfileTCP(l.Addr().String(), id)
		if e != nil {
			t.Fatal(e)
		}
		p.bind(xrayClient{ID: id, Email: id})
		old[id] = &profilePath{profileTCP: p}
		c, e := net.DialTimeout("tcp4", p.listener.Addr().String(), time.Second)
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		until := time.Now().Add(3 * time.Second)
		_ = l.SetDeadline(until)
		s, e := l.Accept()
		if e != nil {
			t.Fatal(e)
		}
		defer s.Close()
		_ = s.SetDeadline(until)
		_ = c.SetDeadline(until)
		clients = append(clients, c)
		servers = append(servers, s)
	}
	send := func(a, b net.Conn, msg string) {
		t.Helper()
		buf := make([]byte, len(msg))
		if _, e := io.Copy(a, strings.NewReader(msg)); e != nil {
			t.Fatal(e)
		}
		if _, e := io.ReadFull(b, buf); e != nil || string(buf) != msg {
			t.Fatal("marker")
		}
	}
	for i := range clients {
		send(clients[i], servers[i], "initial"+string(rune('a'+i)))
	}
	old.retireExcept(profilePaths{"b": old["b"]})
	for _, c := range []net.Conn{clients[0], servers[0]} {
		if _, e := c.Read(make([]byte, 1)); e != io.EOF {
			t.Fatal("revoked endpoint not closed")
		}
	}
	send(clients[1], servers[1], "after")
	send(servers[1], clients[1], "reply")
}

func TestProfileTCPCompatibleOrdinaryHandover(t *testing.T) {
	const tag = "cascade-link-out-chain-d1"
	draw := func(outbound json.RawMessage, exit, route string) []byte {
		return tcpJSON(map[string]any{
			"inbounds":  []any{},
			"outbounds": []json.RawMessage{outbound},
			"routing": map[string]any{"rules": []any{map[string]any{
				"type": "field", "vlessRoute": route, "user": []string{"alice"}, "outboundTag": exit,
			}}},
		})
	}
	socks := func(exit, addr, user string, port int) json.RawMessage {
		return tcpJSON(map[string]any{"tag": exit, "protocol": "socks", "settings": map[string]any{"servers": []any{
			map[string]any{"address": addr, "port": port, "users": []any{map[string]any{"user": user, "pass": "fixture"}}},
		}}})
	}
	freedom := func(exit, redirect string) json.RawMessage {
		return tcpJSON(map[string]any{"tag": exit, "protocol": "freedom", "settings": map[string]any{"redirect": redirect}})
	}

	for _, tc := range []struct {
		name          string
		before, after json.RawMessage
	}{
		{"legacy SOCKS", socks(tag, "127.0.0.1", "fixture", 31443), socks(tag, "127.0.0.1", "fixture", 31444)},
		{"loopback freedom", freedom(tag, "127.0.0.1:31443"), freedom(tag, "127.0.0.1:31444")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &Adapter{}
			raw := draw(tc.before, tag, "1")
			before, paths, err := a.profileTCPConfig(raw, nil)
			defer paths.retireExcept(nil)
			if err != nil || len(paths) == 0 {
				t.Fatalf("compatible direction did not retain its scoped transport: %v", err)
			}
			stable, replay, err := a.profileTCPConfig(raw, paths)
			defer replay.retireExcept(paths)
			if err != nil || !bytes.Equal(stable, before) {
				t.Fatal("identical handover changed the routing proof")
			}
			after, moved, err := a.profileTCPConfig(draw(tc.after, tag, "1"), paths)
			defer moved.retireExcept(paths)
			if err != nil || len(moved) == 0 {
				t.Fatal("could not render changed direction")
			}
			for key := range moved {
				if paths[key] != nil {
					t.Fatal("changed destination reused the former grant")
				}
			}
			oldHash, oldErr := entryRouterHash(before)
			newHash, newErr := entryRouterHash(after)
			if oldErr != nil || newErr != nil || oldHash == newHash {
				t.Fatal("routing proof did not distinguish the changed destination")
			}
			if routing, _, _ := profileChanges(before, after, paths, moved); routing != nil {
				t.Fatal("changed base outbound appeared to be a routing-only update")
			}
		})
	}

	const special = tag + "-p23"
	for _, invalid := range []struct {
		outbound    json.RawMessage
		exit, route string
	}{
		{socks(tag, "192.0.2.8", "fixture", 31443), tag, "1"},
		{socks(tag, "127.0.0.1", "p0", 31443), tag, "1"},
		{socks(tag, "127.0.0.1", "p23", 26001), tag, "1"},
		{socks(special, "127.0.0.1", "p23", 31443), special, "5889"},
		{socks(special, "127.0.0.1", "fixture", 26001), special, "5889"},
		{socks(tag, "127.0.0.1", "fixture", 31443), tag, "5889"},
		{freedom(tag, "192.0.2.8:31443"), tag, "1"},
		{freedom(special, "127.0.0.1:31443"), special, "5889"},
	} {
		a := &Adapter{}
		if _, paths, err := a.profileTCPConfig(draw(invalid.outbound, invalid.exit, invalid.route), nil); err == nil {
			paths.retireExcept(nil)
			t.Error("accepted an invalid or protected direction with an alternate transport")
		}
	}
}
