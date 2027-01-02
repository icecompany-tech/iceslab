package nativegre

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"net/netip"
	"syscall"
	"time"
)

// Linux rtnetlink.h constants absent from syscall.
const (
	greRouteLookupTable = 0x1000 // RTM_F_LOOKUP_TABLE
	greRouteFIBMatch    = 0x2000 // RTM_F_FIB_MATCH
	greRouteUID         = 25     // RTA_UID
	greRouteIPProto     = 27     // RTA_IP_PROTO
)

type greUnderlayReader interface {
	greLinkReader
	route(context.Context, []byte) ([][]byte, error)
}

type greUnderlayNetlink struct{ *greNetlink }

func (r greUnderlayNetlink) route(ctx context.Context, request []byte) ([][]byte, error) {
	kernel := rpdbKernel(r)
	if _, err := kernel.sendRPDB(ctx, syscall.RTM_GETROUTE, 0, request); err != nil {
		return nil, greReadError(err)
	}
	return r.receive(ctx, syscall.RTM_NEWROUTE, false)
}

// readGREUnderlay resolves the unmarked local IPv4 GRE flow in the pinned
// namespace. The result describes routing only, without probing the peer.
func readGREUnderlay(ctx context.Context, namespace uint64, source, peer netip.Addr, ifindex int) (Underlay, error) {
	return readGREPathUnderlay(ctx, namespace, source, peer, syscall.IPPROTO_GRE, ifindex)
}

// readGREGenericUnderlay is a separate observation for callers that have
// independently ruled out protocol-dependent routing. It is not a fallback.
func readGREGenericUnderlay(ctx context.Context, namespace uint64, source, peer netip.Addr, ifindex int) (Underlay, error) {
	return readGREPathUnderlay(ctx, namespace, source, peer, 0, ifindex)
}

func readGREPathUnderlay(ctx context.Context, namespace uint64, source, peer netip.Addr, ipProto byte, ifindex int) (Underlay, error) {
	if namespace == 0 || ifindex <= 0 || ifindex > math.MaxInt32 || source == peer || !validGREPathIPv4(source) || !validGREPathIPv4(peer) {
		return Underlay{}, ErrNativeGREInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	reader, err := openGRENetlink(ctx, namespace)
	if err != nil {
		return Underlay{}, err
	}
	defer reader.close()
	return observeGREUnderlay(ctx, greUnderlayNetlink{reader}, source, peer, ipProto, ifindex)
}

func validGREPathIPv4(addr netip.Addr) bool {
	if !nativeGREIPv4(addr) {
		return false
	}
	first := addr.As4()[0]
	return first != 0 && first < 240
}

func observeGREUnderlay(ctx context.Context, r greUnderlayReader, source, peer netip.Addr, ipProto byte, ifindex int) (Underlay, error) {
	// A resolved lookup alone can hide ECMP by returning a selected hop.
	// Require the full FIB match as well and compare both next hops.
	fib, err := lookupGREPathRoute(ctx, r, source, peer, ipProto, ifindex, true)
	if err != nil {
		return Underlay{}, err
	}
	resolved, err := lookupGREPathRoute(ctx, r, source, peer, ipProto, ifindex, false)
	if err != nil {
		return Underlay{}, err
	}
	if fib.index != resolved.index || fib.table != resolved.table || fib.gateway != resolved.gateway {
		return Underlay{}, greConflict("GRE route lookup and FIB match disagree")
	}

	first, err := readGREPathLink(ctx, r, resolved.index)
	if err != nil {
		return Underlay{}, err
	}
	addresses, err := r.addresses(ctx, resolved.index)
	if err != nil {
		return Underlay{}, err
	}
	matches := 0
	for _, addr := range addresses {
		if addr.local == source {
			if addr.scope != syscall.RT_SCOPE_UNIVERSE || addr.flags&ifaUnusable != 0 {
				return Underlay{}, greConflict("GRE source address is unusable on the resolved underlay")
			}
			matches++
		}
	}
	if matches != 1 {
		return Underlay{}, greConflict("GRE source does not have one assignment on the resolved underlay")
	}
	last, err := readGREPathLink(ctx, r, resolved.index)
	if err != nil {
		return Underlay{}, err
	}
	if first != last {
		return Underlay{}, greConflict("GRE underlay changed while observing source addresses")
	}

	mtu := first.mtu
	for _, cap := range []int{fib.mtu, resolved.mtu} {
		if cap != 0 {
			mtu = min(mtu, cap)
		}
	}
	if mtu < NativeGREMinMTU+nativeGREIPv4KeyedOverhead {
		return Underlay{}, greConflict("GRE underlay effective MTU is too small")
	}
	if err := ctx.Err(); err != nil {
		return Underlay{}, err
	}
	return Underlay{Interface: resolved.index, Source: source, Peer: peer, MTU: mtu}, nil
}

type grePathRoute struct {
	index   int
	table   uint32
	gateway netip.Addr
	mtu     int
}

func lookupGREPathRoute(ctx context.Context, r greUnderlayReader, source, peer netip.Addr, ipProto byte, ifindex int, fib bool) (grePathRoute, error) {
	request := make([]byte, syscall.SizeofRtMsg)
	request[0], request[1], request[2] = syscall.AF_INET, 32, 32
	flags := uint32(greRouteLookupTable)
	if fib {
		flags |= greRouteFIBMatch
	}
	binary.NativeEndian.PutUint32(request[8:], flags)
	request = putGREAttr(request, syscall.RTA_DST, peer.AsSlice())
	request = putGREAttr(request, syscall.RTA_SRC, source.AsSlice())
	request = putGREAttr(request, syscall.RTA_OIF, binary.NativeEndian.AppendUint32(nil, uint32(ifindex)))
	if ipProto != 0 {
		request = putGREAttr(request, greRouteIPProto, []byte{ipProto})
	}
	rows, err := r.route(ctx, request)
	if err != nil {
		return grePathRoute{}, err
	}
	if len(rows) != 1 {
		return grePathRoute{}, greConflict("GRE route lookup did not return exactly one route")
	}
	return parseGREPathRoute(rows[0], source, peer, ipProto, ifindex, fib)
}

func parseGREPathRoute(row []byte, source, peer netip.Addr, ipProto byte, ifindex int, fib bool) (grePathRoute, error) {
	if len(row) < syscall.SizeofRtMsg || row[0] != syscall.AF_INET || row[3] != 0 || row[7] != syscall.RTN_UNICAST ||
		(row[6] != syscall.RT_SCOPE_UNIVERSE && row[6] != syscall.RT_SCOPE_LINK) {
		return grePathRoute{}, greConflict("unexpected GRE route family, scope or type")
	}
	flags := binary.NativeEndian.Uint32(row[8:])
	allowed := uint32(syscall.RTNH_F_ONLINK)
	if !fib {
		allowed |= syscall.RTM_F_CLONED | syscall.RTCF_DIRECTSRC
	}
	if flags & ^allowed != 0 {
		return grePathRoute{}, greConflict("unsupported GRE route flags")
	}
	attrs, err := parseGREAttrs(row[syscall.SizeofRtMsg:], false)
	if err != nil {
		return grePathRoute{}, err
	}
	if err := validateGREPathRouteAttrs(attrs, source, ipProto, fib); err != nil {
		return grePathRoute{}, err
	}

	dest, ok := decodeRPDBPrefix(row[1], attrs[syscall.RTA_DST], true)
	if !ok || !dest.Contains(peer) || !fib && dest.Bits() != 32 {
		return grePathRoute{}, greConflict("GRE route destination does not match the request")
	}
	rawSource := attrs[syscall.RTA_SRC]
	sourceMatches := row[2] == 32 && bytes.Equal(rawSource, source.AsSlice())
	unspecifiedFIBSource := fib && row[2] == 0 && rawSource == nil
	if !sourceMatches && !unspecifiedFIBSource {
		return grePathRoute{}, greConflict("GRE route source does not match the request")
	}

	table, ok := decodeRPDBTable(row[4], attrs[syscall.RTA_TABLE])
	oif := attrs[syscall.RTA_OIF]
	if !ok || table == 0 || table == syscall.RT_TABLE_LOCAL || len(oif) != 4 {
		return grePathRoute{}, greConflict("GRE route table or output interface is ambiguous")
	}
	index := binary.NativeEndian.Uint32(oif)
	if index != uint32(ifindex) {
		return grePathRoute{}, greConflict("GRE route output interface does not match the request")
	}
	var gateway netip.Addr
	if raw, present := attrs[syscall.RTA_GATEWAY]; present {
		if len(raw) != 4 {
			return grePathRoute{}, greConflict("invalid GRE route gateway")
		}
		gateway = netip.AddrFrom4([4]byte(raw))
		if !validGREPathIPv4(gateway) || gateway == source {
			return grePathRoute{}, greConflict("unsupported GRE route gateway")
		}
	}
	mtu, err := grePathRouteMTU(attrs[syscall.RTA_METRICS])
	if err != nil {
		return grePathRoute{}, err
	}
	return grePathRoute{index: int(index), table: table, gateway: gateway, mtu: mtu}, nil
}

func validateGREPathRouteAttrs(attrs map[uint16][]byte, source netip.Addr, ipProto byte, fib bool) error {
	for kind, value := range attrs {
		switch kind {
		case syscall.RTA_DST, syscall.RTA_SRC, syscall.RTA_OIF, syscall.RTA_TABLE, syscall.RTA_GATEWAY:
			// Address and nexthop geometry is validated by parseGREPathRoute.
		case syscall.RTA_PREFSRC:
			if len(value) != 4 || !validGREPathIPv4(netip.AddrFrom4([4]byte(value))) || !fib && !bytes.Equal(value, source.AsSlice()) {
				return greConflict("GRE route preferred source is inconsistent")
			}
		case syscall.RTA_METRICS:
			if len(value) == 0 {
				return greConflict("empty GRE route metrics")
			}
		case syscall.RTA_PRIORITY, greRouteUID:
			if len(value) != 4 {
				return greConflict("invalid GRE route scalar attribute")
			}
		case syscall.RTA_CACHEINFO:
			if fib || len(value) != 32 || binary.NativeEndian.Uint32(value[12:]) != 0 {
				return greConflict("invalid or cloned GRE FIB match")
			}
		case greRouteIPProto:
			if ipProto == 0 || len(value) != 1 || value[0] != ipProto {
				return greConflict("GRE route protocol does not match the request")
			}
		default:
			// Multipath, nexthop IDs, encap and other unvalidated policy
			// attributes cannot prove a single, plain IPv4 output path.
			return greConflict("unsupported or ambiguous GRE route attribute")
		}
	}
	return nil
}

func grePathRouteMTU(raw []byte) (int, error) {
	metrics, err := parseGREAttrs(raw, false)
	if err != nil {
		return 0, err
	}
	var mtu int
	for metric, value := range metrics {
		switch {
		case metric >= syscall.RTAX_LOCK && metric <= 15 || metric == 17:
			if len(value) != 4 {
				return 0, greConflict("invalid GRE route numeric metric")
			}
		case metric == 16: // RTAX_CC_ALGO
			if _, ok := inventoryNulString(value); !ok {
				return 0, greConflict("invalid GRE route congestion-control metric")
			}
		default:
			return 0, greConflict("unsupported GRE route metric")
		}
		if metric == syscall.RTAX_MTU {
			limit := binary.NativeEndian.Uint32(value)
			if limit == 0 || limit > math.MaxUint16 {
				return 0, greConflict("invalid GRE route MTU")
			}
			mtu = int(limit)
		}
	}
	return mtu, nil
}

type grePathLink struct {
	name, kind string
	mtu        int
	flags      uint32
}

func readGREPathLink(ctx context.Context, r greLinkReader, index int) (grePathLink, error) {
	link, err := r.link(ctx, "", index)
	if err != nil {
		return grePathLink{}, err
	}
	mtu := link.attrs[syscall.IFLA_MTU]
	name, ok := inventoryNulString(link.attrs[syscall.IFLA_IFNAME])
	if !ok || len(name) >= syscall.IFNAMSIZ || link.index != index || !link.operational() ||
		link.hardware != syscall.ARPHRD_ETHER || len(mtu) != 4 {
		return grePathLink{}, greConflict("GRE underlay link is not a usable local Ethernet interface")
	}
	info, err := parseGREAttrs(link.attrs[syscall.IFLA_LINKINFO], false)
	if err != nil {
		return grePathLink{}, err
	}
	var kind string
	if value, present := info[iflaInfoKind]; present {
		kind, ok = inventoryNulString(value)
		if !ok {
			return grePathLink{}, greConflict("invalid GRE underlay interface type")
		}
	}
	switch kind {
	case "", "bond", "bridge", "ipvlan", "macvlan", "team", "veth", "vlan":
	default:
		return grePathLink{}, greConflict("unsupported GRE underlay interface type")
	}
	linkMTU := binary.NativeEndian.Uint32(mtu)
	if linkMTU == 0 || linkMTU > math.MaxUint16 {
		return grePathLink{}, greConflict("invalid GRE underlay link MTU")
	}
	return grePathLink{name: name, kind: kind, mtu: int(linkMTU), flags: link.flags}, nil
}
