//go:build linux

package nativegre

import (
	"context"
	"encoding/binary"
	"net/netip"
	"sort"
	"syscall"
)

const (
	inventoryRPDBActionBlackhole   = 6
	inventoryRPDBActionUnreachable = 7
	inventoryRPDBActionProhibit    = 8
)

type inventoryRPDBClaims struct {
	tables     map[uint32]struct{}
	priorities map[uint32]struct{}
	routes     map[netip.Prefix]struct{}
}

func newInventoryRPDBClaims() inventoryRPDBClaims {
	return inventoryRPDBClaims{
		tables:     make(map[uint32]struct{}),
		priorities: make(map[uint32]struct{}),
		routes:     make(map[netip.Prefix]struct{}),
	}
}

// readInventoryRoutes reads the complete RPDB view in the pinned namespace.
// It deliberately does not scope the dump to the adapter's own allocations:
// every occupied table, priority and IPv4 destination is a possible conflict.
func readInventoryRoutes(ctx context.Context, r *greNetlink) (NativeGRELocalResources, error) {
	parts, err := readPartitionRoutes(ctx, r, nil)
	if err != nil {
		return NativeGRELocalResources{}, err
	}
	return parts[0], nil
}

// readPartitionRoutes preserves the foreign view separately from each
// previously verified owner. Owner objects are removed from the foreign view
// only after an exact decode match and exactly one observed row.
func readPartitionRoutes(ctx context.Context, r *greNetlink, owners []inventoryOwner) ([]NativeGRELocalResources, error) {
	if r == nil {
		return nil, ErrNativeGREInvalid
	}
	partition, err := newInventoryRoutePartition(owners)
	if err != nil {
		return nil, err
	}
	kernel := &rpdbKernel{r}
	for _, family := range []byte{syscall.AF_INET, syscall.AF_INET6} {
		for _, query := range []struct {
			request, reply uint16
			rule           bool
		}{
			{syscall.RTM_GETROUTE, syscall.RTM_NEWROUTE, false},
			{syscall.RTM_GETRULE, syscall.RTM_NEWRULE, true},
		} {
			request := make([]byte, rpdbHeaderLen)
			request[0] = family
			if _, err := kernel.sendRPDB(ctx, query.request, syscall.NLM_F_DUMP, request); err != nil {
				return nil, greReadError(err)
			}
			rows, err := kernel.receive(ctx, query.reply, true)
			if err != nil {
				return nil, err
			}
			if err := partition.consume(rows, family, query.rule); err != nil {
				return nil, err
			}
		}
	}
	return partition.result()
}

type inventoryRoutePartition struct {
	owners        []inventoryOwner
	claims        []inventoryRPDBClaims
	matched       []map[rpdbObject]bool
	localSeen     []bool
	ownerByObject map[rpdbObject]int
	scope         rpdbScope
}

func newInventoryRoutePartition(owners []inventoryOwner) (*inventoryRoutePartition, error) {
	p := &inventoryRoutePartition{
		owners:        owners,
		claims:        make([]inventoryRPDBClaims, len(owners)+1),
		matched:       make([]map[rpdbObject]bool, len(owners)),
		localSeen:     make([]bool, len(owners)),
		ownerByObject: make(map[rpdbObject]int),
		scope:         rpdbScope{tables: make(map[uint32]bool), priorities: make(map[uint32]bool)},
	}
	for i, owner := range owners {
		p.claims[i+1] = newInventoryRPDBClaims()
		p.matched[i] = make(map[rpdbObject]bool, len(owner.objects))
		for object := range owner.objects {
			if previous, exists := p.ownerByObject[object]; exists && previous != i+1 {
				return nil, greConflict("RPDB object belongs to multiple inventory owners")
			}
			p.ownerByObject[object] = i + 1
			if object.rule {
				p.scope.tables[object.match.Table] = true
				p.scope.priorities[object.match.Priority] = true
			} else {
				p.scope.tables[object.route.Table] = true
			}
		}
	}
	p.claims[0] = newInventoryRPDBClaims()
	return p, nil
}

func (p *inventoryRoutePartition) consume(rows [][]byte, family byte, rule bool) error {
	for _, row := range rows {
		object, relevant, decodeErr := decodeRPDBRow(row, family, rule, p.scope)
		if decodeErr == nil && relevant {
			if ownerIndex, owned := p.ownerByObject[object]; owned {
				if p.matched[ownerIndex-1][object] {
					return greConflict("duplicate acknowledged RPDB owner object")
				}
				p.matched[ownerIndex-1][object] = true
				addInventoryRPDBObject(&p.claims[ownerIndex], object)
				continue
			}
		}

		if !rule {
			prefix, ifindex, local, err := inventoryLocalRoute(row, family)
			if err != nil {
				return err
			}
			if local {
				p.claims[0].tables[255] = struct{}{}
				ownerIndex := 0
				for i, owner := range p.owners {
					want := netip.PrefixFrom(owner.drawing.Netlink.Tunnel.LocalInner.Addr(), 32)
					if owner.index == ifindex && want == prefix {
						if ownerIndex != 0 {
							return greConflict("local GRE address belongs to multiple inventory owners")
						}
						ownerIndex = i + 1
					}
				}
				if ownerIndex != 0 {
					if p.localSeen[ownerIndex-1] {
						return greConflict("duplicate local GRE address inventory")
					}
					p.localSeen[ownerIndex-1] = true
					p.claims[ownerIndex].routes[prefix] = struct{}{}
					continue
				}
			}
		}

		part, err := decodeInventoryRPDBRows([][]byte{row}, family, rule)
		if err != nil {
			return err
		}
		mergeInventoryRPDBClaims(&p.claims[0], part)
	}
	return nil
}

func (p *inventoryRoutePartition) result() ([]NativeGRELocalResources, error) {
	for i, owner := range p.owners {
		if len(p.matched[i]) != len(owner.objects) || !p.localSeen[i] {
			return nil, greConflict("inventory owner object or local address was not observed")
		}
	}
	resources := make([]NativeGRELocalResources, len(p.claims))
	for i, part := range p.claims {
		resources[i] = inventoryRPDBResources(part)
	}
	return resources, nil
}

func mergeInventoryRPDBClaims(dst *inventoryRPDBClaims, src inventoryRPDBClaims) {
	for table := range src.tables {
		dst.tables[table] = struct{}{}
	}
	for priority := range src.priorities {
		dst.priorities[priority] = struct{}{}
	}
	for route := range src.routes {
		dst.routes[route] = struct{}{}
	}
}

func addInventoryRPDBObject(claims *inventoryRPDBClaims, object rpdbObject) {
	if object.rule {
		if object.match.Table != 0 {
			claims.tables[object.match.Table] = struct{}{}
		}
		claims.priorities[object.match.Priority] = struct{}{}
		return
	}
	claims.tables[object.route.Table] = struct{}{}
	if object.route.Destination != defaultIPv4 {
		claims.routes[object.route.Destination] = struct{}{}
	}
}

func inventoryLocalRoute(row []byte, family byte) (netip.Prefix, int, bool, error) {
	if family != syscall.AF_INET || len(row) < rpdbHeaderLen || row[0] != syscall.AF_INET || row[1] != 32 ||
		row[2] != 0 || row[3] != 0 || row[4] != 255 || row[5] != syscall.RTPROT_KERNEL || row[6] != syscall.RT_SCOPE_HOST ||
		row[7] != syscall.RTN_LOCAL || binary.NativeEndian.Uint32(row[8:]) != 0 {
		return netip.Prefix{}, 0, false, nil
	}
	attrs, err := parseGREAttrs(row[rpdbHeaderLen:], false)
	if err != nil {
		return netip.Prefix{}, 0, false, err
	}
	if len(attrs) != 4 || !rpdbAttrsWithin(attrs, syscall.RTA_TABLE, syscall.RTA_DST, syscall.RTA_PREFSRC, syscall.RTA_OIF) ||
		len(attrs[syscall.RTA_DST]) != 4 || len(attrs[syscall.RTA_PREFSRC]) != 4 ||
		string(attrs[syscall.RTA_DST]) != string(attrs[syscall.RTA_PREFSRC]) {
		return netip.Prefix{}, 0, false, nil
	}
	table, ok := decodeRPDBTable(row[4], attrs[syscall.RTA_TABLE])
	if !ok || table != 255 {
		return netip.Prefix{}, 0, false, nil
	}
	prefix, ok := decodeRPDBPrefix(row[1], attrs[syscall.RTA_DST], false)
	if !ok || len(attrs[syscall.RTA_OIF]) != 4 {
		return netip.Prefix{}, 0, false, nil
	}
	return prefix, int(binary.NativeEndian.Uint32(attrs[syscall.RTA_OIF])), true, nil
}

func inventoryRPDBResources(claims inventoryRPDBClaims) NativeGRELocalResources {
	resources := NativeGRELocalResources{
		Routes:     make([]netip.Prefix, 0, len(claims.routes)),
		Tables:     make([]uint32, 0, len(claims.tables)),
		Priorities: make([]uint32, 0, len(claims.priorities)),
	}
	for route := range claims.routes {
		resources.Routes = append(resources.Routes, route)
	}
	for table := range claims.tables {
		resources.Tables = append(resources.Tables, table)
	}
	for priority := range claims.priorities {
		resources.Priorities = append(resources.Priorities, priority)
	}
	sort.Slice(resources.Routes, func(i, j int) bool { return resources.Routes[i].String() < resources.Routes[j].String() })
	sort.Slice(resources.Tables, func(i, j int) bool { return resources.Tables[i] < resources.Tables[j] })
	sort.Slice(resources.Priorities, func(i, j int) bool { return resources.Priorities[i] < resources.Priorities[j] })
	return resources
}

func decodeInventoryRPDBRows(rows [][]byte, family byte, rule bool) (inventoryRPDBClaims, error) {
	claims := newInventoryRPDBClaims()
	for _, row := range rows {
		if len(row) < rpdbHeaderLen || row[0] != family {
			return inventoryRPDBClaims{}, greConflict("malformed RPDB inventory row")
		}
		attrs, err := parseGREAttrs(row[rpdbHeaderLen:], false)
		if err != nil {
			return inventoryRPDBClaims{}, err
		}
		table, ok := decodeRPDBTable(row[4], attrs[rpdbFRATable])
		if !ok {
			return inventoryRPDBClaims{}, greConflict("ambiguous RPDB inventory table")
		}
		if rule {
			terminal := false
			if table == 0 {
				switch row[7] {
				case inventoryRPDBActionBlackhole, inventoryRPDBActionUnreachable, inventoryRPDBActionProhibit:
					terminal = true
				default:
					return inventoryRPDBClaims{}, greConflict("RPDB rule has zero table without terminal action")
				}
			} else if row[7] != rpdbToTable {
				return inventoryRPDBClaims{}, greConflict("RPDB rule has unsupported action")
			} else {
				claims.tables[table] = struct{}{}
			}
			rawPriority := attrs[rpdbFRAPriority]
			if terminal && rawPriority == nil {
				return inventoryRPDBClaims{}, greConflict("terminal RPDB rule has no priority")
			}
			var priority uint32
			if rawPriority != nil {
				if len(rawPriority) != 4 {
					return inventoryRPDBClaims{}, greConflict("ambiguous RPDB inventory priority")
				}
				priority = binary.NativeEndian.Uint32(rawPriority)
			}
			claims.priorities[priority] = struct{}{}
			continue
		}
		if table == 0 {
			return inventoryRPDBClaims{}, greConflict("ambiguous RPDB inventory table")
		}
		claims.tables[table] = struct{}{}

		switch family {
		case syscall.AF_INET:
			if row[1] > 32 {
				return inventoryRPDBClaims{}, greConflict("invalid IPv4 RPDB route prefix")
			}
			destination, ok := decodeRPDBPrefix(row[1], attrs[syscall.RTA_DST], true)
			if !ok {
				return inventoryRPDBClaims{}, greConflict("unrepresentable IPv4 RPDB route")
			}
			if destination != defaultIPv4 {
				claims.routes[destination] = struct{}{}
			}
		case syscall.AF_INET6:
			if row[1] > 128 {
				return inventoryRPDBClaims{}, greConflict("invalid IPv6 RPDB route prefix")
			}
			if raw := attrs[syscall.RTA_DST]; raw != nil && len(raw) != 16 {
				return inventoryRPDBClaims{}, greConflict("unrepresentable IPv6 RPDB route")
			}
		default:
			return inventoryRPDBClaims{}, greConflict("unexpected RPDB address family")
		}
	}
	return claims, nil
}
