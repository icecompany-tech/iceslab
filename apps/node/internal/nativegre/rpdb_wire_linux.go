package nativegre

import (
	"encoding/binary"
	"net/netip"
	"syscall"
)

const (
	rpdbProtocol         = 237 // installation-reserved RTPROT/FRA_PROTOCOL
	rpdbFRAIIF           = 3
	rpdbFRAPriority      = 6
	rpdbFRASuppressGroup = 13
	rpdbFRASuppressLen   = 14
	rpdbFRATable         = 15
	rpdbFRAProtocol      = 21
	rpdbToTable          = 1
	rpdbCompatTable      = 252
	rpdbHeaderLen        = 12   // rtmsg and fib_rule_hdr
	rpdbIIFDetached      = 0x08 // FIB_RULE_IIF_DETACHED
)

type rpdbObject struct {
	rule  bool
	route Route
	oif   int
	match Rule
	iif   string
}

func routeRPDBObject(route Route, ifindex int) rpdbObject {
	object := rpdbObject{route: route}
	if route.Kind == TunnelRoute {
		object.oif = ifindex
	}
	return object
}

func ruleRPDBObject(rule Rule, iif string) rpdbObject {
	// Ingress provenance is verified by the adapter. The kernel stores its
	// resolved IIF name in the rule, including lo for local output.
	rule.Ingress = SelectorOrigin{}
	return rpdbObject{rule: true, match: rule, iif: iif}
}

func rpdbU32(b []byte, kind uint16, value uint32) []byte {
	return putGREAttr(b, kind, binary.NativeEndian.AppendUint32(nil, value))
}

func rpdbAddress(b []byte, kind uint16, prefix netip.Prefix) []byte {
	if prefix.IsValid() && prefix.Bits() != 0 {
		return putGREAttr(b, kind, prefix.Addr().AsSlice())
	}
	return b
}

func encodeRPDBObject(obj rpdbObject) []byte {
	header := make([]byte, rpdbHeaderLen)
	header[0] = syscall.AF_INET
	if obj.rule {
		header[1], header[2], header[7] = rpdbPrefixLen(obj.match.To), rpdbPrefixLen(obj.match.From), rpdbToTable
		data := rpdbAddress(header, syscall.RTA_DST, obj.match.To)
		data = rpdbAddress(data, syscall.RTA_SRC, obj.match.From)
		data = rpdbU32(data, rpdbFRATable, obj.match.Table)
		data = rpdbU32(data, rpdbFRAPriority, obj.match.Priority)
		data = putGREAttr(data, rpdbFRAIIF, append([]byte(obj.iif), 0))
		return putGREAttr(data, rpdbFRAProtocol, []byte{rpdbProtocol})
	}
	header[1], header[5], header[7] = rpdbPrefixLen(obj.route.Destination), rpdbProtocol, syscall.RTN_UNREACHABLE
	if obj.route.Kind == TunnelRoute {
		header[7] = syscall.RTN_UNICAST
		// The inner /31 was assigned with NOPREFIXROUTE. Explicit ONLINK
		// keeps gateway validation inside this dedicated table and ifindex.
		binary.NativeEndian.PutUint32(header[8:], syscall.RTNH_F_ONLINK)
	}
	data := rpdbAddress(header, syscall.RTA_DST, obj.route.Destination)
	data = rpdbU32(data, syscall.RTA_TABLE, obj.route.Table)
	data = rpdbU32(data, syscall.RTA_PRIORITY, obj.route.Metric)
	if obj.route.Kind == TunnelRoute {
		data = putGREAttr(data, syscall.RTA_GATEWAY, obj.route.Via.AsSlice())
		data = rpdbU32(data, syscall.RTA_OIF, uint32(obj.oif))
	}
	return data
}

func rpdbPrefixLen(prefix netip.Prefix) byte {
	if !prefix.IsValid() {
		return 0
	}
	return byte(prefix.Bits())
}

func decodeRPDBRow(body []byte, family byte, isRule bool, scope rpdbScope) (rpdbObject, bool, error) {
	if len(body) < rpdbHeaderLen || body[0] != family {
		return rpdbObject{}, false, greConflict("malformed RPDB reply")
	}
	attrs, err := parseGREAttrs(body[rpdbHeaderLen:], false)
	if err != nil {
		return rpdbObject{}, false, err
	}
	table, ok := decodeRPDBTable(body[4], attrs[syscall.RTA_TABLE])
	if !ok {
		return rpdbObject{}, false, greConflict("ambiguous RPDB table")
	}
	if isRule {
		return decodeRPDBRule(body, attrs, scope, table)
	}
	if !scope.tables[table] {
		return rpdbObject{}, false, nil
	}
	obj, err := decodeRPDBRoute(body, attrs, table)
	return obj, true, err
}

func decodeRPDBTable(short byte, extended []byte) (uint32, bool) {
	if extended == nil {
		return uint32(short), true
	}
	if len(extended) != 4 {
		return 0, false
	}
	table := binary.NativeEndian.Uint32(extended)
	return table, uint32(short) == table || short == 0 || short == rpdbCompatTable && table > 255
}

func decodeRPDBRoute(body []byte, attrs map[uint16][]byte, table uint32) (rpdbObject, error) {
	if body[0] != syscall.AF_INET || body[2] != 0 || body[3] != 0 || body[5] != rpdbProtocol ||
		body[6] != syscall.RT_SCOPE_UNIVERSE || !rpdbAttrsWithin(attrs, syscall.RTA_TABLE, syscall.RTA_DST,
		syscall.RTA_PRIORITY, syscall.RTA_GATEWAY, syscall.RTA_OIF) {
		return rpdbObject{}, greConflict("foreign route in RPDB table")
	}
	dest, ok := decodeRPDBPrefix(body[1], attrs[syscall.RTA_DST], true)
	metric := attrs[syscall.RTA_PRIORITY]
	if !ok || len(metric) != 4 {
		return rpdbObject{}, greConflict("unconfirmed RPDB route material")
	}
	route := Route{Table: table, Destination: dest, Metric: binary.NativeEndian.Uint32(metric)}
	flags := binary.NativeEndian.Uint32(body[8:])
	switch body[7] {
	case syscall.RTN_UNREACHABLE:
		if flags != 0 || attrs[syscall.RTA_GATEWAY] != nil || attrs[syscall.RTA_OIF] != nil {
			return rpdbObject{}, greConflict("unexpected unreachable route nexthop")
		}
		route.Kind = UnreachableRoute
		return routeRPDBObject(route, 0), nil
	case syscall.RTN_UNICAST:
		gateway, oif := attrs[syscall.RTA_GATEWAY], attrs[syscall.RTA_OIF]
		if flags != syscall.RTNH_F_ONLINK || len(gateway) != 4 || len(oif) != 4 {
			return rpdbObject{}, greConflict("RPDB tunnel route lacks exact ONLINK nexthop")
		}
		route.Kind, route.Via = TunnelRoute, netip.AddrFrom4([4]byte(gateway))
		return routeRPDBObject(route, int(binary.NativeEndian.Uint32(oif))), nil
	default:
		return rpdbObject{}, greConflict("unexpected route type in RPDB table")
	}
}

func decodeRPDBRule(body []byte, attrs map[uint16][]byte, scope rpdbScope, table uint32) (rpdbObject, bool, error) {
	rawPriority := attrs[rpdbFRAPriority]
	var priority uint32
	if rawPriority != nil {
		if len(rawPriority) != 4 {
			return rpdbObject{}, false, greConflict("ambiguous RPDB priority")
		}
		priority = binary.NativeEndian.Uint32(rawPriority)
	}
	if !scope.tables[table] && !scope.priorities[priority] {
		return rpdbObject{}, false, nil
	}
	tag := attrs[rpdbFRAProtocol]
	flags := binary.NativeEndian.Uint32(body[8:])
	// The kernel reports a detached IIF after the named device disappears.
	// Cleanup still compares every configured field with the saved rule.
	flagsOK := flags == 0 || scope.allowDetachedIngress && flags == rpdbIIFDetached
	if body[0] != syscall.AF_INET || body[3] != 0 || body[5] != 0 || body[6] != 0 || body[7] != rpdbToTable ||
		!flagsOK || len(tag) != 1 || tag[0] != rpdbProtocol ||
		!rpdbAttrsWithin(attrs, rpdbFRATable, rpdbFRAPriority, rpdbFRAProtocol, rpdbFRAIIF,
			syscall.RTA_DST, syscall.RTA_SRC, rpdbFRASuppressGroup, rpdbFRASuppressLen) ||
		!optionalNetlinkU32(attrs, rpdbFRASuppressGroup, ^uint32(0)) ||
		!optionalNetlinkU32(attrs, rpdbFRASuppressLen, ^uint32(0)) {
		return rpdbObject{}, true, greConflict("foreign rule in RPDB table or priority")
	}
	from, srcOK := decodeRPDBPrefix(body[2], attrs[syscall.RTA_SRC], false)
	to, dstOK := decodeRPDBPrefix(body[1], attrs[syscall.RTA_DST], false)
	rawIIF := attrs[rpdbFRAIIF]
	if !srcOK || !dstOK || len(rawIIF) < 2 || rawIIF[len(rawIIF)-1] != 0 || !validRPDBIfName(string(rawIIF[:len(rawIIF)-1])) {
		return rpdbObject{}, true, greConflict("unconfirmed RPDB rule selectors")
	}
	return ruleRPDBObject(Rule{Table: table, Priority: priority, From: from, To: to}, string(rawIIF[:len(rawIIF)-1])), true, nil
}

func decodeRPDBPrefix(bits byte, raw []byte, defaultRoute bool) (netip.Prefix, bool) {
	if bits == 0 && raw == nil {
		if defaultRoute {
			return defaultIPv4, true
		}
		return netip.Prefix{}, true
	}
	if len(raw) != 4 || bits > 32 {
		return netip.Prefix{}, false
	}
	prefix := netip.PrefixFrom(netip.AddrFrom4([4]byte(raw)), int(bits))
	return prefix, prefix == prefix.Masked()
}

func rpdbAttrsWithin(attrs map[uint16][]byte, accepted ...uint16) bool {
	for attr := range attrs {
		found := false
		for _, allow := range accepted {
			found = found || attr == allow
		}
		if !found {
			return false
		}
	}
	return true
}

func validRPDBIfName(name string) bool {
	if len(name) == 0 || len(name) >= syscall.IFNAMSIZ {
		return false
	}
	for _, ch := range name {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' || ch == '.' {
			continue
		}
		return false
	}
	return true
}
