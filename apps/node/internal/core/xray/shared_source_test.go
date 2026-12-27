package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

const (
	sharedSourcePoolIP   = "10.77.0.11"
	sharedSourceSecondIP = "10.77.0.12"
	sharedSourceBinding  = "shared-pool-binding"
)

var sharedSourceUsers = [...]core.User{
	{UserID: "abcdef30-0000-4000-8000-000000000001", XrayUUID: "abcdef31-0000-4000-8000-000000000001"},
	{UserID: "abcdef30-0000-4000-8000-000000000002", XrayUUID: "abcdef31-0000-4000-8000-000000000002"},
	{UserID: "abcdef30-0000-4000-8000-000000000003", XrayUUID: "abcdef31-0000-4000-8000-000000000003"},
}

type sharedSourceRule struct {
	User, InboundTag, IP, Protocol []string
	Port, OutboundTag              string
}

type sharedSourceDrawing struct {
	Inbounds []struct {
		Tag, Protocol string
		Port          int
		Settings      struct{ Clients []xrayClient }
	}
	Outbounds []struct{ Tag, Protocol, SendThrough string }
	Routing   struct {
		DomainStrategy string
		Rules          []sharedSourceRule
	}
}

func decodeSharedSource(t *testing.T, raw []byte) sharedSourceDrawing {
	t.Helper()
	var doc sharedSourceDrawing
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func (d sharedSourceDrawing) rulesFor(id string) []sharedSourceRule {
	var rules []sharedSourceRule
	for _, rule := range d.Routing.Rules {
		if slices.Contains(rule.User, id) {
			rules = append(rules, rule)
		}
	}
	return rules
}

func assertSharedSourceMember(t *testing.T, doc sharedSourceDrawing, id, bindingTag, ip string) {
	t.Helper()
	out := "direct-source-" + id
	if n := slices.IndexFunc(doc.Outbounds, func(o struct{ Tag, Protocol, SendThrough string }) bool {
		return o.Tag == out && o.Protocol == "freedom" && o.SendThrough == ip
	}); n <= 0 {
		t.Fatal("missing scoped freedom outbound with the requested sendThrough")
	}
	want := []sharedSourceRule{
		{User: []string{id}, InboundTag: []string{bindingTag}, Protocol: []string{"dns"}, OutboundTag: "blocked"},
		{User: []string{id}, InboundTag: []string{bindingTag}, Port: "53", OutboundTag: "blocked"},
		{User: []string{id}, InboundTag: []string{bindingTag}, IP: []string{"0.0.0.0/0"}, OutboundTag: out},
		{User: []string{id}, OutboundTag: "blocked"},
	}
	if got := doc.rulesFor(id); !reflect.DeepEqual(got, want) {
		t.Fatal("the member's DNS, exact binding/IPv4 allow, or final no-Direct rule differs")
	}
	allow, sharedDNS, smtp := -1, -1, -1
	for i, r := range doc.Routing.Rules {
		switch {
		case r.OutboundTag == out:
			allow = i
		case r.OutboundTag == "dns-out":
			sharedDNS = i
		case r.OutboundTag == "blocked" && r.Port == "25":
			smtp = i
		}
		if i > sharedDNS && sharedDNS >= 0 && r.OutboundTag == "blocked" && slices.Equal(r.User, []string{id}) &&
			(slices.Equal(r.Protocol, []string{"dns"}) || r.Port == "53") {
			t.Fatal("member DNS protection appears after shared DNS")
		}
	}
	if allow <= smtp || smtp < 0 || sharedDNS < 0 || doc.Routing.DomainStrategy != "IPIfNonMatch" {
		t.Fatal("global restrictions or routing strategy do not protect the scoped route")
	}
}

// This tests the production renderer independently of adapter lifecycle.
func TestSharedSourceRendererKeepsTwoUsersOnOneIPAndRevokesOnlyOne(t *testing.T) {
	const tag = "shared-pool-test-vless"
	inbounds := []InboundConfig{{ID: sharedSourceBinding, Tag: tag, ListenPort: 24541, Security: "none", Subprotocol: "vless"}}
	ips := [...]string{sharedSourcePoolIP, sharedSourcePoolIP, sharedSourceSecondIP}
	members := make([]xrayClient, 0, len(sharedSourceUsers))
	for i, u := range sharedSourceUsers {
		members = append(members, xrayClient{Email: u.UserID, ID: u.XrayUUID, Inbounds: sharedSourceBinding, SourceIPv4: ips[i]})
	}
	initial, err := renderMultiConfig(inbounds, members, nil, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := decodeSharedSource(t, initial)
	if len(doc.Inbounds) != 2 || doc.Inbounds[0].Tag != tag || doc.Inbounds[0].Protocol != "vless" || doc.Inbounds[0].Port != 24541 ||
		len(doc.Outbounds) != 6 || doc.Outbounds[0].Tag != "direct" || doc.Outbounds[0].SendThrough != "" {
		t.Fatal("the shared fixture changed the VLESS listener or ordinary Direct")
	}
	assertMembers := func(doc sharedSourceDrawing, want []xrayClient) {
		t.Helper()
		clients := doc.Inbounds[0].Settings.Clients
		if len(clients) != len(want) {
			t.Fatal("the listener has the wrong number of credentials")
		}
		for _, member := range want {
			if !slices.ContainsFunc(clients, func(c xrayClient) bool { return c.Email == member.Email && c.ID == member.ID }) {
				t.Fatal("the listener has the wrong credential scope")
			}
			assertSharedSourceMember(t, doc, member.Email, tag, member.SourceIPv4)
		}
	}
	assertMembers(doc, members)
	invalid := slices.Clone(members)
	invalid[0].SourceIPv4 = "240.0.0.1"
	if blob, err := renderMultiConfig(inbounds, invalid, nil, 0, nil, nil); !errors.Is(err, errSourceIdentity) || len(blob) != 0 {
		t.Fatal("the renderer accepted a partial or Direct drawing after a source was rejected")
	}
	remaining, err := renderMultiConfig(inbounds, members[1:], nil, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(remaining, []byte(members[0].Email)) || bytes.Contains(remaining, []byte(members[0].ID)) {
		t.Fatal("the withdrawn credential still had an inbound or outbound")
	}
	after := decodeSharedSource(t, remaining)
	if len(after.Inbounds) != len(doc.Inbounds) || len(after.Outbounds) != len(doc.Outbounds)-1 {
		t.Fatal("withdrawing one member also changed the available listeners or surviving outbounds")
	}
	assertMembers(after, members[1:])
}

func TestSharedSourceAdapterIsolatesThreeGrantsAndOrdinaryReplay(t *testing.T) {
	a := multiAdapter(t)
	if err := a.ApplyIdentifiedInbound(sharedSourceBinding, 24541, []byte(`{"security":"none","subprotocol":"vless"}`)); err != nil {
		t.Fatal(err)
	}
	ips := [...]string{sharedSourcePoolIP, sharedSourcePoolIP, sharedSourceSecondIP}
	assigned := func(addr netip.Addr) bool {
		return addr.String() == sharedSourcePoolIP || addr.String() == sharedSourceSecondIP
	}
	deadline := time.Now().Add(time.Minute)
	for i, user := range sharedSourceUsers {
		if err := a.addUserOnSourceWithLease(user, sharedSourceBinding, ips[i], assigned, sourceLease{1, deadline}); err != nil {
			t.Fatalf("member %d refused: %v", i, err)
		}
	}
	assert := func(indices ...int) {
		t.Helper()
		blob := readSourceConfig(t, a)
		doc := decodeSharedSource(t, blob)
		if len(doc.Inbounds[0].Settings.Clients) != len(indices) {
			t.Fatal("the user operation changed unrelated listener membership")
		}
		for i, user := range sharedSourceUsers {
			if slices.Contains(indices, i) {
				assertSharedSourceMember(t, doc, user.UserID, doc.Inbounds[0].Tag, ips[i])
			} else if bytes.Contains(blob, []byte(user.XrayUUID)) || len(doc.rulesFor(user.UserID)) != 0 {
				t.Fatal("removed source credential can still reach a route")
			}
		}
	}
	assert(0, 1, 2)
	if err := a.AddUser(sharedSourceUsers[1]); !errors.Is(err, errSourceScope) {
		t.Fatal("ordinary roster could broaden a live source grant")
	}
	alias := core.User{UserID: "abcdef30-0000-4000-8000-000000000004", XrayUUID: sharedSourceUsers[2].XrayUUID}
	if err := a.AddUserOn(alias, []string{sharedSourceBinding}); !errors.Is(err, errSourceIdentity) {
		t.Fatal("an ordinary identity reused a live source credential")
	}
	first, second := sharedSourceUsers[0], sharedSourceUsers[1]
	if err := a.addUserOnSourceWithLease(first, sharedSourceBinding, "10.77.0.13", assigned, sourceLease{2, deadline}); !errors.Is(err, errSourceIPv4) {
		t.Fatal("an unassigned source was accepted")
	}
	if err := a.AddUserOn(first, []string{sharedSourceBinding}); !errors.Is(err, errSourceScope) {
		t.Fatal("ordinary roster reopened a refused source grant")
	}
	assert(1, 2)
	if err := a.RemoveUser(second.UserID); err != nil {
		t.Fatal(err)
	}
	if err := a.AddUserOn(second, []string{sharedSourceBinding}); !errors.Is(err, errSourceScope) {
		t.Fatal("ordinary roster reopened a revoked source grant")
	}
	assert(2)
}

func TestSharedSourceAdapterRetriesWhenPeerExpiresDuringRendering(t *testing.T) {
	c := &pickyCore{}
	a, _ := pickyAdapter(t, c)
	if err := a.ApplyIdentifiedInbound(sharedSourceBinding, 24541, []byte(`{"security":"none","subprotocol":"vless"}`)); err != nil {
		t.Fatal(err)
	}
	first, second, joining := sharedSourceUsers[0], sharedSourceUsers[1], sharedSourceUsers[2]
	assigned := func(addr netip.Addr) bool {
		return addr.String() == sharedSourcePoolIP || addr.String() == sharedSourceSecondIP
	}
	short, long := time.Now().Add(time.Second), time.Now().Add(20*time.Second)
	if err := a.addUserOnSourceWithLease(first, sharedSourceBinding, sharedSourcePoolIP, assigned, sourceLease{1, short}); err != nil {
		t.Fatal(err)
	}
	if err := a.addUserOnSourceWithLease(second, sharedSourceBinding, sharedSourcePoolIP, assigned, sourceLease{1, long}); err != nil {
		t.Fatal(err)
	}
	blocked := false
	a.mu.Lock()
	a.cfg.RunCmd = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "-test" {
			blob, err := os.ReadFile(args[2])
			if err != nil {
				return nil, err
			}
			if bytes.Contains(blob, []byte(first.UserID)) && bytes.Contains(blob, []byte(joining.UserID)) {
				blocked = true
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(3 * time.Second):
					return nil, errors.New("expired rendering was not cancelled")
				}
			}
		}
		return c.run(ctx, bin, args...)
	}
	a.mu.Unlock()
	if err := a.addUserOnSourceWithLease(joining, sharedSourceBinding, sharedSourceSecondIP, assigned, sourceLease{1, long}); err != nil || !blocked {
		t.Fatalf("peer expiry interrupted a valid concurrent grant: %v", err)
	}
	final := readSourceConfig(t, a)
	if bytes.Contains(final, []byte(first.XrayUUID)) {
		t.Fatal("retry admitted an expired source")
	}
	doc := decodeSharedSource(t, final)
	assertSharedSourceMember(t, doc, second.UserID, doc.Inbounds[0].Tag, sharedSourcePoolIP)
	assertSharedSourceMember(t, doc, joining.UserID, doc.Inbounds[0].Tag, sharedSourceSecondIP)
}
