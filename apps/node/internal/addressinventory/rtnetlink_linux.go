package addressinventory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"syscall"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type linuxLink struct {
	name, kind string
	hardware   uint16
	up         bool
}

const (
	linkInfoKind    = 1    // IFLA_INFO_KIND
	addressFlags    = 8    // IFA_FLAGS
	routeVia        = 18   // RTA_VIA
	dumpInterrupted = 0x10 // NLM_F_DUMP_INTR
)

func collectLinux(ctx context.Context) ([]sourceAddress, []dto.AddressRoute, error) {
	return collectNetlink(ctx, syscall.NetlinkRIB)
}

func collectNetlink(ctx context.Context, dump func(int, int) ([]byte, error)) ([]sourceAddress, []dto.AddressRoute, error) {
	links := make(map[uint32]linuxLink)
	var addresses []sourceAddress
	var routes []dto.AddressRoute
	for _, request := range []struct{ get, message, header int }{
		{syscall.RTM_GETLINK, syscall.RTM_NEWLINK, syscall.SizeofIfInfomsg},
		{syscall.RTM_GETADDR, syscall.RTM_NEWADDR, syscall.SizeofIfAddrmsg},
		{syscall.RTM_GETROUTE, syscall.RTM_NEWROUTE, syscall.SizeofRtMsg},
	} {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		raw, err := dump(request.get, syscall.AF_UNSPEC)
		if err != nil {
			return nil, nil, fmt.Errorf("read netlink dump: %w", err)
		}
		messages, err := syscall.ParseNetlinkMessage(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("parse netlink dump: %w", err)
		}
		complete := false
		for _, m := range messages {
			if m.Header.Flags&dumpInterrupted != 0 {
				return nil, nil, fmt.Errorf("netlink dump interrupted")
			}
			if m.Header.Type == syscall.NLMSG_DONE {
				complete = len(m.Data) == 0 || len(m.Data) >= 4 && binary.NativeEndian.Uint32(m.Data) == 0
			}
			if int(m.Header.Type) != request.message {
				continue
			}
			if len(m.Data) < request.header {
				return nil, nil, fmt.Errorf("truncated netlink message")
			}
			attrs, err := parseAttributes(m.Data[request.header:])
			if err != nil {
				return nil, nil, err
			}
			switch request.get {
			case syscall.RTM_GETLINK:
				if err := recordLink(m.Data, attrs, links); err != nil {
					return nil, nil, err
				}
			case syscall.RTM_GETADDR:
				if address, ok := readAddress(m.Data, attrs, links); ok {
					addresses = append(addresses, address)
				}
			case syscall.RTM_GETROUTE:
				entries, err := readRoutes(m.Data, attrs, links)
				if err != nil {
					return nil, nil, err
				}
				routes = append(routes, entries...)
			}
		}
		if !complete {
			return nil, nil, fmt.Errorf("incomplete netlink dump")
		}
	}
	slices.SortFunc(addresses, func(a, b sourceAddress) int {
		return cmp.Or(cmp.Compare(a.interfaceName, b.interfaceName), a.prefix.Addr().Compare(b.prefix.Addr()), cmp.Compare(b.prefix.Bits(), a.prefix.Bits()))
	})
	addresses = slices.CompactFunc(addresses, func(a, b sourceAddress) bool {
		return a.interfaceName == b.interfaceName && a.prefix.Addr() == b.prefix.Addr()
	})
	slices.SortFunc(routes, func(a, b dto.AddressRoute) int {
		return cmp.Or(cmp.Compare(a.Interface, b.Interface), cmp.Compare(a.Destination, b.Destination),
			cmp.Compare(a.Gateway, b.Gateway), cmp.Compare(a.Table, b.Table))
	})
	return addresses, slices.Compact(routes), nil
}

func parseAttributes(raw []byte) (map[uint16][]byte, error) {
	attrs := make(map[uint16][]byte)
	for len(raw) != 0 {
		if len(raw) < 4 {
			return nil, fmt.Errorf("short netlink attribute")
		}
		size := int(binary.NativeEndian.Uint16(raw))
		next := (size + 3) &^ 3
		if size < 4 || next > len(raw) {
			return nil, fmt.Errorf("invalid netlink attribute length")
		}
		attrs[binary.NativeEndian.Uint16(raw[2:])&0x3fff] = raw[4:size]
		raw = raw[next:]
	}
	return attrs, nil
}

func attrUint32(raw []byte) uint32 {
	if len(raw) != 4 {
		return 0
	}
	return binary.NativeEndian.Uint32(raw)
}

func recordLink(data []byte, attrs map[uint16][]byte, links map[uint32]linuxLink) error {
	info, err := parseAttributes(attrs[syscall.IFLA_LINKINFO])
	if err != nil {
		return err
	}
	raw := attrs[syscall.IFLA_IFNAME]
	name := bytes.TrimRight(raw, "\x00")
	if len(name) == 0 || len(name) >= syscall.IFNAMSIZ || len(name) == len(raw) || bytes.IndexByte(name, 0) >= 0 {
		return fmt.Errorf("invalid interface name in netlink dump")
	}
	link := linuxLink{
		name:     string(name),
		kind:     string(bytes.TrimRight(info[linkInfoKind], "\x00")),
		hardware: binary.NativeEndian.Uint16(data[2:]),
		up:       binary.NativeEndian.Uint32(data[8:])&syscall.IFF_UP != 0,
	}
	if state := attrs[syscall.IFLA_OPERSTATE]; len(state) != 0 {
		// IF_OPER_UNKNOWN (e.g. tunnel devices) or IF_OPER_UP.
		link.up = link.up && (state[0] == 0 || state[0] == 6)
	}
	links[binary.NativeEndian.Uint32(data[4:])] = link
	return nil
}

func familyIP(raw []byte, family byte) netip.Addr {
	switch family {
	case syscall.AF_INET:
		if len(raw) == 4 {
			return netip.AddrFrom4([4]byte(raw))
		}
	case syscall.AF_INET6:
		if len(raw) == 16 {
			ip := netip.AddrFrom16([16]byte(raw))
			if !ip.Is4In6() {
				return ip
			}
		}
	}
	return netip.Addr{}
}

func readAddress(data []byte, attrs map[uint16][]byte, links map[uint32]linuxLink) (sourceAddress, bool) {
	link, exists := links[binary.NativeEndian.Uint32(data[4:])]
	raw := attrs[syscall.IFA_LOCAL]
	if len(raw) == 0 {
		raw = attrs[syscall.IFA_ADDRESS]
	}
	ip := familyIP(raw, data[0])
	prefix := netip.PrefixFrom(ip, int(data[1]))
	if !exists || !prefix.IsValid() {
		return sourceAddress{}, false
	}
	flags := attrUint32(attrs[addressFlags]) | uint32(data[2])
	kind := addressKind(link, ip)
	eligible := flags&(syscall.IFA_F_TENTATIVE|syscall.IFA_F_DADFAILED|syscall.IFA_F_DEPRECATED) == 0
	return sourceAddress{interfaceName: link.name, prefix: prefix, up: link.up, kind: kind,
		probe: link.up && kind == "host" && data[3] == syscall.RT_SCOPE_UNIVERSE && eligible}, true
}

func addressKind(link linuxLink, ip netip.Addr) string {
	switch link.kind {
	case "veth", "macvlan", "ipvlan":
		return "container"
	case "gre", "gretap", "ip6gre", "ip6gretap", "ipip", "sit", "ip6tnl", "erspan", "ip6erspan",
		"tun", "tap", "wireguard", "amneziawg", "vxlan", "geneve", "xfrm", "vti", "vti6", "bareudp":
		return "tunnel"
	case "dummy", "bridge", "ifb":
		return "internal"
	}
	if !ip.IsGlobalUnicast() {
		return "internal"
	}
	if link.kind == "bond" || link.kind == "vlan" || link.kind == "" && link.hardware == syscall.ARPHRD_ETHER {
		return "host"
	}
	return "unknown"
}

func readRoutes(data []byte, attrs map[uint16][]byte, links map[uint32]linuxLink) ([]dto.AddressRoute, error) {
	family := data[0]
	raw := attrs[syscall.RTA_DST]
	if len(raw) == 0 && data[1] == 0 {
		var zero [16]byte
		raw = zero[:]
		if family == syscall.AF_INET {
			raw = zero[:4]
		}
	}
	prefix := netip.PrefixFrom(familyIP(raw, family), int(data[1]))
	if !prefix.IsValid() {
		return nil, nil
	}
	table := uint32(data[4])
	if n := attrUint32(attrs[syscall.RTA_TABLE]); n != 0 {
		table = n
	}
	base := dto.AddressRoute{Destination: prefix.Masked().String(), Table: strconv.FormatUint(uint64(table), 10)}
	var routes []dto.AddressRoute
	add := func(index uint32, a map[uint16][]byte) {
		// Device-less policies and cross-family gateways have no exact wire representation.
		link, exists := links[index]
		if !exists || len(a[routeVia]) != 0 {
			return
		}
		route := base
		route.Interface = interfaceLabel(link.name)
		if gateway := a[syscall.RTA_GATEWAY]; len(gateway) != 0 {
			ip := familyIP(gateway, family)
			if !ip.IsValid() {
				return
			}
			route.Gateway = ip.String()
		}
		routes = append(routes, route)
	}
	if hops := attrs[syscall.RTA_MULTIPATH]; len(hops) != 0 {
		for len(hops) != 0 {
			const header = syscall.SizeofRtNexthop
			if len(hops) < header {
				return nil, fmt.Errorf("truncated netlink next hop")
			}
			size := int(binary.NativeEndian.Uint16(hops))
			next := (size + 3) &^ 3
			if size < header || next > len(hops) {
				return nil, fmt.Errorf("invalid netlink next hop length")
			}
			fields, err := parseAttributes(hops[header:size])
			if err != nil {
				return nil, err
			}
			add(binary.NativeEndian.Uint32(hops[4:]), fields)
			hops = hops[next:]
		}
	} else {
		add(attrUint32(attrs[syscall.RTA_OIF]), attrs)
	}
	return routes, nil
}
