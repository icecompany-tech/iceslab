package addressinventory

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"syscall"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestAddressNetlinkIPv4IPv6LocalPeerAndRouteTables(t *testing.T) {
	const name = "eth\\é"
	const label = "ifname:6574685cc3a9"
	link := make([]byte, syscall.SizeofIfInfomsg)
	binary.NativeEndian.PutUint16(link[2:], syscall.ARPHRD_ETHER)
	binary.NativeEndian.PutUint32(link[4:], 9)
	binary.NativeEndian.PutUint32(link[8:], syscall.IFF_UP)
	addr4 := []byte{syscall.AF_INET, 24, 0, 0, 0, 0, 0, 0}
	addr6 := []byte{syscall.AF_INET6, 64, syscall.IFA_F_TENTATIVE, 0, 0, 0, 0, 0}
	binary.NativeEndian.PutUint32(addr4[4:], 9)
	binary.NativeEndian.PutUint32(addr6[4:], 9)
	ipv4 := netip.MustParseAddr("10.0.0.8")
	ipv6 := netip.MustParseAddr("2001:db8::8")
	dev, table := make([]byte, 4), make([]byte, 4)
	binary.NativeEndian.PutUint32(dev, 9)
	binary.NativeEndian.PutUint32(table, 1024)
	route4 := make([]byte, syscall.SizeofRtMsg)
	route4[0], route4[4] = syscall.AF_INET, syscall.RT_TABLE_MAIN
	route6 := make([]byte, syscall.SizeofRtMsg)
	route6[0], route6[1] = syscall.AF_INET6, 64
	gw := netip.MustParseAddr("10.0.0.1")
	dumps := map[int][]byte{
		syscall.RTM_GETLINK: fixtureNetlinkMessage(syscall.RTM_NEWLINK, link,
			fixtureNetlinkAttr(syscall.IFLA_IFNAME, []byte(name+"\x00"))),
		syscall.RTM_GETADDR: slices.Concat(
			fixtureNetlinkMessage(syscall.RTM_NEWADDR, addr4,
				fixtureNetlinkAttr(syscall.IFA_LOCAL, ipv4.AsSlice()), fixtureNetlinkAttr(syscall.IFA_ADDRESS, gw.AsSlice())),
			fixtureNetlinkMessage(syscall.RTM_NEWADDR, addr6, fixtureNetlinkAttr(syscall.IFA_ADDRESS, ipv6.AsSlice()))),
		syscall.RTM_GETROUTE: slices.Concat(
			fixtureNetlinkMessage(syscall.RTM_NEWROUTE, route4,
				fixtureNetlinkAttr(syscall.RTA_OIF, dev), fixtureNetlinkAttr(syscall.RTA_GATEWAY, gw.AsSlice())),
			fixtureNetlinkMessage(syscall.RTM_NEWROUTE, route6, fixtureNetlinkAttr(syscall.RTA_OIF, dev),
				fixtureNetlinkAttr(syscall.RTA_DST, ipv6.AsSlice()), fixtureNetlinkAttr(syscall.RTA_TABLE, table))),
	}
	addresses, routes, err := collectNetlink(t.Context(), func(req, _ int) ([]byte, error) {
		return slices.Concat(dumps[req], fixtureNetlinkMessage(syscall.NLMSG_DONE, nil)), nil
	})
	if err != nil || len(addresses) != 2 || !addresses[0].probe || addresses[0].prefix.Addr() != ipv4 ||
		addresses[1].probe || addresses[1].prefix.Addr() != ipv6 ||
		addresses[0].interfaceName != name || addresses[1].interfaceName != name {
		t.Fatalf("unexpected addresses: %+v, %v", addresses, err)
	}
	want := []dto.AddressRoute{
		{Interface: label, Destination: "0.0.0.0/0", Gateway: "10.0.0.1", Table: "254"},
		{Interface: label, Destination: "2001:db8::/64", Table: "1024"},
	}
	if !slices.Equal(routes, want) {
		t.Fatalf("got routes %+v, want %+v", routes, want)
	}
	_, _, err = collectNetlink(t.Context(), func(req, _ int) ([]byte, error) { return dumps[req], nil })
	if err == nil {
		t.Fatal("partial kernel dump was accepted")
	}
}

func TestAddressNetlinkRejectsMalformedKernelNameWithoutDisclosure(t *testing.T) {
	header := make([]byte, syscall.SizeofIfInfomsg)
	cases := []string{"", "\x00", "synthetic\x00tail\x00", "unterminated", "1234567890123456\x00"}
	for _, name := range cases {
		links := make(map[uint32]linuxLink)
		err := recordLink(header, map[uint16][]byte{syscall.IFLA_IFNAME: []byte(name)}, links)
		if err == nil || err.Error() != "invalid interface name in netlink dump" || len(links) != 0 {
			t.Fatalf("malformed name was accepted or leaked: %v", err)
		}
	}
}

func fixtureNetlinkMessage(kind uint16, header []byte, attrs ...[]byte) []byte {
	payload := slices.Concat(append([][]byte{header}, attrs...)...)
	raw := make([]byte, syscall.NLMSG_HDRLEN+len(payload))
	binary.NativeEndian.PutUint32(raw, uint32(len(raw)))
	binary.NativeEndian.PutUint16(raw[4:], kind)
	copy(raw[syscall.NLMSG_HDRLEN:], payload)
	return raw
}

func fixtureNetlinkAttr(kind uint16, value []byte) []byte {
	size := 4 + len(value)
	raw := make([]byte, (size+3)&^3)
	binary.NativeEndian.PutUint16(raw, uint16(size))
	binary.NativeEndian.PutUint16(raw[2:], kind)
	copy(raw[4:], value)
	return raw
}
