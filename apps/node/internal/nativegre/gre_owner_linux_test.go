package nativegre

import (
	"context"
	"encoding/binary"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"syscall"
	"testing"
)

func ownerFixture(t *testing.T) (Endpoint, JournalIdentity, Owner, Tunnel) {
	t.Helper()
	f := testFixture()
	drawing, err := Compile(f.plan, f.pair, f.entry, f.exit.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	owner, tunnel := drawing.Fence.Owner, drawing.Fence.Tunnel
	endpoint := Endpoint{Namespace: owner.Namespace, NodeID: owner.NodeID, Generation: owner.Generation}
	id := JournalIdentity{StoreID: testID(80), NodeID: owner.NodeID, Namespace: owner.Namespace}
	return endpoint, id, owner, tunnel
}

func nlAttr(kind uint16, data []byte) []byte {
	size := 4 + len(data)
	padded := make([]byte, alignedNetlink(size))
	binary.NativeEndian.PutUint16(padded, uint16(size))
	binary.NativeEndian.PutUint16(padded[2:], kind)
	copy(padded[4:], data)
	return padded
}

func nlU32(value uint32) []byte { return binary.NativeEndian.AppendUint32(nil, value) }

func nlText(value string) []byte { return append([]byte(value), 0) }

func greParams(tunnel Tunnel, overrides map[uint16][]byte) []byte {
	params := map[uint16][]byte{
		greLink:      nlU32(uint32(tunnel.UnderlayIndex)),
		greIFlags:    binary.BigEndian.AppendUint16(nil, greWireKey),
		greOFlags:    binary.BigEndian.AppendUint16(nil, greWireKey),
		greIKey:      binary.BigEndian.AppendUint32(nil, tunnel.Key),
		greOKey:      binary.BigEndian.AppendUint32(nil, tunnel.Key),
		greLocal:     tunnel.LocalOuter.AsSlice(),
		greRemote:    tunnel.RemoteOuter.AsSlice(),
		grePMTUDisc:  {1},
		greIgnoreDF:  {0},
		greEncapType: {0, 0},
	}
	maps.Copy(params, overrides)
	var attrs []byte
	for _, kind := range slices.Sorted(maps.Keys(params)) {
		attrs = append(attrs, nlAttr(kind, params[kind])...)
	}
	return attrs
}

func linkInfo(kind string, data []byte) []byte {
	return append(nlAttr(iflaInfoKind, nlText(kind)), nlAttr(iflaInfoData|0x8000, data)...)
}

type greOwnerFixture struct {
	drawing Tunnel
	alias   string
	first   greLinkSnapshot
	last    greLinkSnapshot
	parent  greLinkSnapshot
	inner   []greAddress
	outer   []greAddress
	calls   []string
}

func newGREOwnerFixture(t *testing.T) *greOwnerFixture {
	t.Helper()
	_, id, owner, tunnel := ownerFixture(t)
	alias, err := GRETunnelAlias(id, owner, tunnel)
	if err != nil {
		t.Fatal(err)
	}
	link := func() greLinkSnapshot {
		return greLinkSnapshot{hardware: syscall.ARPHRD_IPGRE, index: 66, flags: syscall.IFF_UP | syscall.IFF_POINTOPOINT,
			attrs: map[uint16][]byte{
				syscall.IFLA_IFNAME:   nlText(tunnel.Name),
				syscall.IFLA_IFALIAS:  nlText(alias),
				syscall.IFLA_MTU:      nlU32(uint32(tunnel.MTU)),
				syscall.IFLA_LINKINFO: linkInfo("gre", greParams(tunnel, nil)),
			}}
	}
	return &greOwnerFixture{
		drawing: tunnel, alias: alias, first: link(), last: link(),
		parent: greLinkSnapshot{index: tunnel.UnderlayIndex, flags: syscall.IFF_UP,
			attrs: map[uint16][]byte{syscall.IFLA_MTU: nlU32(1500)}},
		inner: []greAddress{{local: tunnel.LocalInner.Addr(), peer: tunnel.LocalInner.Addr(), prefix: 31, flags: ifaPermanent | ifaNoPrefixRoute}},
		outer: []greAddress{{local: tunnel.LocalOuter}},
	}
}

func (f *greOwnerFixture) link(_ context.Context, name string, index int) (greLinkSnapshot, error) {
	switch {
	case name == f.drawing.Name && index == 0:
		f.calls = append(f.calls, "by-name")
		return f.first, nil
	case name == "" && index == f.drawing.UnderlayIndex:
		f.calls = append(f.calls, "underlay")
		return f.parent, nil
	case name == "" && index == f.first.index:
		f.calls = append(f.calls, "by-index")
		return f.last, nil
	default:
		return greLinkSnapshot{}, ErrNativeGREInvalid
	}
}

func (f *greOwnerFixture) addresses(_ context.Context, index int) ([]greAddress, error) {
	f.calls = append(f.calls, "addresses:"+strconv.Itoa(index))
	if index == f.first.index {
		return f.inner, nil
	}
	if index == f.drawing.UnderlayIndex {
		return f.outer, nil
	}
	return nil, ErrNativeGREInvalid
}

func TestGREOwnerVerifiesLinkAndAssignedAddresses(t *testing.T) {
	f := newGREOwnerFixture(t)
	got, err := verifyGRETunnel(t.Context(), f, f.drawing, f.alias)
	wantCalls := []string{"by-name", "addresses:66", "underlay", "addresses:" + strconv.Itoa(f.drawing.UnderlayIndex), "by-index"}
	if err != nil || got != f.first.index || !slices.Equal(f.calls, wantCalls) {
		t.Fatalf("verify = %d, %v, calls %v", got, err, f.calls)
	}
}

func TestGREOwnerRejectsUnconfirmedObjects(t *testing.T) {
	cases := []struct {
		name string
		edit func(*greOwnerFixture)
	}{
		{"unowned-alias", func(f *greOwnerFixture) { f.first.attrs[syscall.IFLA_IFALIAS] = nlText("other") }},
		{"dummy-with-exact-alias", func(f *greOwnerFixture) {
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("dummy", nil)
		}},
		{"hardware", func(f *greOwnerFixture) { f.first.hardware = syscall.ARPHRD_ETHER }},
		{"link-down", func(f *greOwnerFixture) { f.first.flags &^= syscall.IFF_UP }},
		{"mtu", func(f *greOwnerFixture) { f.first.attrs[syscall.IFLA_MTU] = nlU32(1401) }},
		{"foreign-parent", func(f *greOwnerFixture) { f.first.attrs[syscall.IFLA_LINK] = nlU32(99) }},
		{"cross-netns", func(f *greOwnerFixture) { f.first.attrs[iflaLinkNetNSID] = nlU32(0) }},
		{"enslaved", func(f *greOwnerFixture) { f.first.attrs[syscall.IFLA_MASTER] = nlU32(8) }},
		{"zero-owner-marker", func(f *greOwnerFixture) { delete(f.first.attrs, syscall.IFLA_IFALIAS) }},
		{"wrong-key-endianness", func(f *greOwnerFixture) {
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("gre", greParams(f.drawing,
				map[uint16][]byte{greIKey: binary.LittleEndian.AppendUint32(nil, f.drawing.Key)}))
		}},
		{"outbound-key", func(f *greOwnerFixture) {
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("gre", greParams(f.drawing,
				map[uint16][]byte{greOKey: binary.BigEndian.AppendUint32(nil, f.drawing.Key+1)}))
		}},
		{"remote-outer", func(f *greOwnerFixture) {
			wrong := f.drawing
			wrong.RemoteOuter = netip.MustParseAddr("192.0.2.44")
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("gre", greParams(wrong, nil))
		}},
		{"gre-extra-header", func(f *greOwnerFixture) {
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("gre", greParams(f.drawing,
				map[uint16][]byte{greIFlags: binary.BigEndian.AppendUint16(nil, greWireKey|0x8000)}))
		}},
		{"no-pmtu", func(f *greOwnerFixture) {
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("gre", greParams(f.drawing, map[uint16][]byte{grePMTUDisc: {0}}))
		}},
		{"udp-encapsulation", func(f *greOwnerFixture) {
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("gre", greParams(f.drawing, map[uint16][]byte{greEncapType: {1, 0}}))
		}},
		{"kernel-metadata", func(f *greOwnerFixture) {
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("gre", greParams(f.drawing, map[uint16][]byte{greCollectMetadata: nil}))
		}},
		{"duplicate-gre-attribute", func(f *greOwnerFixture) {
			f.first.attrs[syscall.IFLA_LINKINFO] = linkInfo("gre", append(greParams(f.drawing, nil), nlAttr(grePMTUDisc, []byte{1})...))
		}},
		{"underlay-mtu", func(f *greOwnerFixture) { f.parent.attrs[syscall.IFLA_MTU] = nlU32(1427) }},
		{"outer-not-assigned", func(f *greOwnerFixture) { f.outer = nil }},
		{"outer-unusable", func(f *greOwnerFixture) { f.outer[0].flags = ifaUnusable }},
		{"extra-inner-address", func(f *greOwnerFixture) { f.inner = append(f.inner, greAddress{}) }},
		{"inner-prefix-route", func(f *greOwnerFixture) { f.inner[0].flags = ifaPermanent }},
		{"inner-peer", func(f *greOwnerFixture) { f.inner[0].peer = netip.MustParseAddr("198.51.100.9") }},
		{"changed-identity-on-reread", func(f *greOwnerFixture) { f.last.attrs[syscall.IFLA_IFALIAS] = nlText("other") }},
		{"changed-ifindex-on-reread", func(f *greOwnerFixture) { f.last.index++ }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newGREOwnerFixture(t)
			tc.edit(f)
			got, err := verifyGRETunnel(t.Context(), f, f.drawing, f.alias)
			if got != 0 || !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("verify = %d, %v", got, err)
			}
		})
	}
}

func TestGREAliasBindsJournalGenerationAndDrawing(t *testing.T) {
	endpoint, id, owner, tunnel := ownerFixture(t)
	alias, err := GRETunnelAlias(id, owner, tunnel)
	if err != nil {
		t.Fatal(err)
	}
	previous := owner
	previous.Generation = testID(81)
	otherID := id
	otherID.StoreID = testID(82)
	otherTunnel := tunnel
	otherTunnel.Key++
	for _, test := range []struct {
		id     JournalIdentity
		owner  Owner
		tunnel Tunnel
	}{
		{id, previous, tunnel},
		{otherID, owner, tunnel},
		{id, owner, otherTunnel},
	} {
		another, err := GRETunnelAlias(test.id, test.owner, test.tunnel)
		if err != nil || another == alias {
			t.Fatalf("owner marker did not change: %v", err)
		}
	}
	action, err := NewLinuxOwnedGRETunnel(endpoint, id)
	if err != nil {
		t.Fatal(err)
	}
	if index, err := action(t.Context(), previous, tunnel); index != 0 || !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("stale generation observed: %d, %v", index, err)
	}
}

func netlinkGREFixture(kind, flags uint16, seq, port uint32, data []byte) []byte {
	msg := make([]byte, alignedNetlink(syscall.NLMSG_HDRLEN+len(data)))
	binary.NativeEndian.PutUint32(msg, uint32(syscall.NLMSG_HDRLEN+len(data)))
	binary.NativeEndian.PutUint16(msg[4:], kind)
	binary.NativeEndian.PutUint16(msg[6:], flags)
	binary.NativeEndian.PutUint32(msg[8:], seq)
	binary.NativeEndian.PutUint32(msg[12:], port)
	copy(msg[syscall.NLMSG_HDRLEN:], data)
	return msg
}

func TestGRENetlinkRepliesFailClosed(t *testing.T) {
	const seq, port = 4, 17
	msg := netlinkGREFixture(syscall.RTM_NEWADDR, syscall.NLM_F_MULTI, seq, port, []byte{1})
	done := netlinkGREFixture(syscall.NLMSG_DONE, syscall.NLM_F_MULTI, seq, port, nlU32(0))
	packet := append(slices.Clone(msg), done...)
	if rows, complete, err := parseGREReplies(packet, syscall.RTM_NEWADDR, true, seq, port); err != nil || !complete || len(rows) != 1 {
		t.Fatalf("complete multipart reply not accepted: %v", err)
	}
	tests := map[string][]byte{
		"sequence":    netlinkGREFixture(syscall.RTM_NEWADDR, syscall.NLM_F_MULTI, seq+1, port, []byte{1}),
		"port":        netlinkGREFixture(syscall.RTM_NEWADDR, syscall.NLM_F_MULTI, seq, port+1, []byte{1}),
		"interrupted": netlinkGREFixture(syscall.RTM_NEWADDR, syscall.NLM_F_MULTI|netlinkDumpIntr, seq, port, []byte{1}),
		"wrong-kind":  netlinkGREFixture(syscall.RTM_NEWLINK, syscall.NLM_F_MULTI, seq, port, []byte{1}),
		"dump-error":  netlinkGREFixture(syscall.NLMSG_DONE, syscall.NLM_F_MULTI, seq, port, nlU32(1)),
		"no-multi":    netlinkGREFixture(syscall.RTM_NEWADDR, 0, seq, port, []byte{1}),
		"short":       msg[:4],
		"trailing":    append(slices.Clone(packet), 0),
		"after-done":  append(slices.Clone(packet), msg...),
	}
	for name, reply := range tests {
		t.Run(name, func(t *testing.T) {
			if result, _, err := parseGREReplies(reply, syscall.RTM_NEWADDR, true, seq, port); err == nil || result != nil {
				t.Fatal("unconfirmed rtnetlink data accepted")
			}
		})
	}
}
