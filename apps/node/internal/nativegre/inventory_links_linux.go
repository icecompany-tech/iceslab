package nativegre

import (
	"bytes"
	"context"
	"encoding/binary"
	"maps"
	"net/netip"
	"syscall"
	"time"
)

type inventoryLink struct {
	greLinkSnapshot
	name      string
	kind      string
	operUp    bool
	addresses []greAddress
	kindData  []byte
}

type inventoryLinkDump func(context.Context, uint16, uint16, []byte) ([][]byte, error)

// readInventoryLinks reads from an already namespace-bound route socket.
func readInventoryLinks(ctx context.Context, r *greNetlink) (NativeGRELocalResources, error) {
	result, err := readPartitionLinks(ctx, r, nil)
	if err != nil {
		return NativeGRELocalResources{}, err
	}
	return result[0], nil
}

func readPartitionLinks(ctx context.Context, r *greNetlink, owners []inventoryOwner) ([]NativeGRELocalResources, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	kernel := rpdbKernel{r}
	return readPartitionLinkDumps(ctx, func(ctx context.Context, request, reply uint16, body []byte) ([][]byte, error) {
		if _, err := kernel.sendRPDB(ctx, request, syscall.NLM_F_DUMP, body); err != nil {
			return nil, greReadError(err)
		}
		return r.receive(ctx, reply, true)
	}, owners)
}

func readInventoryLinkDumps(ctx context.Context, dump inventoryLinkDump) (NativeGRELocalResources, error) {
	result, err := readPartitionLinkDumps(ctx, dump, nil)
	if err != nil {
		return NativeGRELocalResources{}, err
	}
	return result[0], nil
}

func readPartitionLinkDumps(ctx context.Context, dump inventoryLinkDump, owners []inventoryOwner) ([]NativeGRELocalResources, error) {
	links, err := dumpInventoryLinks(ctx, dump)
	if err != nil {
		return nil, err
	}
	request := make([]byte, syscall.SizeofIfAddrmsg)
	request[0] = syscall.AF_INET
	rows, err := dump(ctx, syscall.RTM_GETADDR, syscall.RTM_NEWADDR, request)
	if err != nil {
		return nil, err
	}
	if err := attachInventoryAddresses(rows, links); err != nil {
		return nil, err
	}
	confirmed, err := dumpInventoryLinks(ctx, dump)
	if err != nil {
		return nil, err
	}
	// The dumps are not an atomic kernel transaction. Reject visible changes
	// before treating an address row as belonging to the link seen by ifindex.
	if !maps.EqualFunc(links, confirmed, sameInventoryLink) {
		return nil, greConflict("link inventory changed during IPv4 address dump")
	}
	result, err := partitionInventoryLinks(links, owners)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func dumpInventoryLinks(ctx context.Context, dump inventoryLinkDump) (map[int]*inventoryLink, error) {
	rows, err := dump(ctx, syscall.RTM_GETLINK, syscall.RTM_NEWLINK, make([]byte, syscall.SizeofIfInfomsg))
	if err != nil {
		return nil, err
	}
	return parseInventoryLinks(rows)
}

func sameInventoryLink(first, second *inventoryLink) bool {
	if first.name != second.name || first.kind != second.kind || first.hardware != second.hardware || first.flags != second.flags {
		return false
	}
	for _, attr := range [...]uint16{syscall.IFLA_IFALIAS, syscall.IFLA_OPERSTATE, syscall.IFLA_MTU, syscall.IFLA_LINK, syscall.IFLA_MASTER, iflaLinkNetNSID} {
		a, present := first.attrs[attr]
		b, stillPresent := second.attrs[attr]
		if present != stillPresent || !bytes.Equal(a, b) {
			return false
		}
	}
	// Ignore unrelated statistics and hardware-driver payloads.
	return first.kind != "gre" || bytes.Equal(first.kindData, second.kindData)
}

func parseInventoryLinks(rows [][]byte) (map[int]*inventoryLink, error) {
	links := make(map[int]*inventoryLink, len(rows))
	names := make(map[string]bool, len(rows))
	for _, raw := range rows {
		link, err := parseGRELink(raw)
		if err != nil {
			return nil, err
		}
		name, ok := inventoryNulString(link.attrs[syscall.IFLA_IFNAME])
		if !ok || len(name) >= syscall.IFNAMSIZ || links[link.index] != nil || names[name] {
			return nil, greConflict("invalid or duplicate link inventory identity")
		}
		info, err := parseGREAttrs(link.attrs[syscall.IFLA_LINKINFO], false)
		if err != nil {
			return nil, err
		}
		var kind string
		if rawKind, present := info[iflaInfoKind]; present {
			kind, ok = inventoryNulString(rawKind)
			if !ok {
				return nil, greConflict("invalid link inventory kind")
			}
		}
		state, present := link.attrs[syscall.IFLA_OPERSTATE]
		if present && (len(state) != 1 || state[0] > 6) {
			return nil, greConflict("invalid link operational state")
		}
		// IFLA_LINK_NETNSID describes the peer of a local veth, not the owner
		// of the local link as returned by this namespace-bound socket.
		up := link.flags&syscall.IFF_UP != 0 && link.flags&syscall.IFF_LOOPBACK == 0 &&
			(!present || state[0] == 0 || state[0] == 6)
		links[link.index] = &inventoryLink{greLinkSnapshot: link, name: name, kind: kind, operUp: up, kindData: info[iflaInfoData]}
		names[name] = true
	}
	return links, nil
}

func inventoryNulString(raw []byte) (string, bool) {
	if len(raw) < 2 || bytes.IndexByte(raw, 0) != len(raw)-1 {
		return "", false
	}
	return string(raw[:len(raw)-1]), true
}

func attachInventoryAddresses(rows [][]byte, links map[int]*inventoryLink) error {
	for _, raw := range rows {
		addr, err := parseGREAddress(raw)
		if err != nil {
			return err
		}
		link := links[int(binary.NativeEndian.Uint32(raw[4:]))]
		if link == nil || addr.local.IsUnspecified() {
			return greConflict("unrepresentable local IPv4 address inventory")
		}
		link.addresses = append(link.addresses, addr)
	}
	return nil
}

func addInventoryTunnels(tunnels map[NativeGRETunnelClaim]struct{}, link *inventoryLink) error {
	// Ethernet gretap and ERSPAN have separate receive paths from IPv4 L3 GRE.
	if link.kind != "gre" && link.hardware != syscall.ARPHRD_IPGRE {
		return nil
	}
	if link.kind != "gre" || link.hardware != syscall.ARPHRD_IPGRE {
		return greConflict("inconsistent IPv4 GRE link kind")
	}
	params, err := parseGREAttrs(link.kindData, false)
	if err != nil {
		return err
	}
	for kind, value := range params {
		var size int
		switch kind {
		case greLink, greIKey, greOKey, greLocal, greRemote, greFlowInfo, greFlags, greFWMark:
			size = 4
		case greIFlags, greOFlags, greEncapType, greEncapFlags, greEncapSPort, greEncapDPort:
			size = 2
		case greTTL, greTOS, grePMTUDisc, greEncapLimit, greIgnoreDF:
			size = 1
		default:
			return greConflict("unrepresentable IPv4 GRE link parameter")
		}
		if len(value) != size {
			return greConflict("invalid IPv4 GRE parameter size")
		}
	}
	if len(params[greLocal]) != 4 || len(params[greRemote]) != 4 {
		return greConflict("missing IPv4 GRE endpoints")
	}
	in, err := inventoryTunnelKey(params[greIFlags], params[greIKey])
	if err != nil {
		return err
	}
	out, err := inventoryTunnelKey(params[greOFlags], params[greOKey])
	if err != nil {
		return err
	}
	local := netip.AddrFrom4([4]byte(params[greLocal]))
	remote := netip.AddrFrom4([4]byte(params[greRemote]))
	if local.IsUnspecified() && remote.IsUnspecified() && inventoryIdleGREFallback(link, params) {
		return nil
	}
	if !nativeGREIPv4(local) || !nativeGREIPv4(remote) || local == remote {
		return greConflict("unrepresentable IPv4 GRE wildcard or endpoint")
	}
	tunnels[NativeGRETunnelClaim{LocalOuter: local, RemoteOuter: remote, Key: in}] = struct{}{}
	tunnels[NativeGRETunnelClaim{LocalOuter: local, RemoteOuter: remote, Key: out}] = struct{}{}
	return nil
}

func inventoryTunnelKey(flags, key []byte) (uint32, error) {
	if len(flags) != 2 || len(key) != 4 {
		return 0, greConflict("missing IPv4 GRE key or flags")
	}
	bits := binary.BigEndian.Uint16(flags)
	value := binary.BigEndian.Uint32(key)
	const checksumOrSequence = 0x8000 | 0x1000
	if bits & ^uint16(greWireKey|checksumOrSequence) != 0 || bits&greWireKey == 0 && value != 0 {
		return 0, greConflict("unrepresentable IPv4 GRE key flags")
	}
	return value, nil
}

func inventoryIdleGREFallback(link *inventoryLink, params map[uint16][]byte) bool {
	// An administratively down gre0 cannot receive wildcard IP GRE traffic.
	// Only the unconfigured fallback is exempt. Other wildcard links fail closed.
	if link.name != "gre0" || len(link.addresses) != 0 ||
		link.flags&(syscall.IFF_UP|syscall.IFF_RUNNING|syscall.IFF_LOOPBACK|syscall.IFF_POINTOPOINT) != 0 ||
		!emptyGREOwnerMarker(link.greLinkSnapshot) {
		return false
	}
	if _, foreign := link.attrs[iflaLinkNetNSID]; foreign ||
		!optionalNetlinkU32(link.attrs, syscall.IFLA_LINK, 0) || !optionalNetlinkU32(link.attrs, syscall.IFLA_MASTER, 0) {
		return false
	}
	for kind, value := range params {
		if kind == grePMTUDisc && value[0] <= 1 {
			continue
		}
		if !zeroGREAttr(value, len(value)) {
			return false
		}
	}
	return true
}
