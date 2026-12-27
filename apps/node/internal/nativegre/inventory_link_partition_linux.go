package nativegre

import (
	"cmp"
	"maps"
	"net/netip"
	"slices"
	"syscall"
)

type inventoryLinkClaims struct {
	addresses map[netip.Addr]struct{}
	tunnels   map[NativeGRETunnelClaim]struct{}
}

func partitionInventoryLinks(links map[int]*inventoryLink, owners []inventoryOwner) ([]NativeGRELocalResources, error) {
	buckets := make([]inventoryLinkClaims, len(owners)+1)
	for i := range buckets {
		buckets[i] = inventoryLinkClaims{addresses: make(map[netip.Addr]struct{}), tunnels: make(map[NativeGRETunnelClaim]struct{})}
	}
	owned := make(map[int]int, len(owners))
	for i, owner := range owners {
		link := links[owner.index]
		if link == nil || owned[owner.index] != 0 {
			return nil, greConflict("verified GRE interface missing or claimed twice")
		}
		if err := checkInventoryOwnedLink(link, owner); err != nil {
			return nil, err
		}
		owned[owner.index] = i + 1
	}

	assigned := make(map[netip.Addr]bool)
	for index, link := range links {
		bucket := &buckets[owned[index]]
		if err := addInventoryTunnels(bucket.tunnels, link); err != nil {
			return nil, err
		}
		for _, addr := range link.addresses {
			bucket.addresses[addr.local] = struct{}{}
			_, duplicate := assigned[addr.local]
			// Count all observations, even down or managed links, before
			// selecting unambiguous local SNAT candidates.
			assigned[addr.local] = !duplicate && inventorySNATCandidate(link, addr)
		}
	}

	result := make([]NativeGRELocalResources, len(buckets))
	for i, bucket := range buckets {
		if len(bucket.addresses) > 16384 || len(bucket.tunnels) > 16384 {
			return nil, greConflict("IPv4 link inventory exceeds wire limit")
		}
		result[i] = bucket.resources()
	}
	for _, addr := range result[0].Addresses {
		if assigned[addr] {
			result[0].AssignedSNAT = append(result[0].AssignedSNAT, addr)
		}
	}
	return result, nil
}

func checkInventoryOwnedLink(link *inventoryLink, owner inventoryOwner) error {
	tunnel := owner.drawing.Netlink.Tunnel
	if err := checkGRELink(link.greLinkSnapshot, tunnel, owner.alias); err != nil {
		return err
	}
	if len(link.addresses) != 1 {
		return greConflict("verified GRE inner IPv4 address count changed")
	}
	addr := link.addresses[0]
	if addr.local != tunnel.LocalInner.Addr() || addr.peer != addr.local || addr.prefix != 31 ||
		addr.scope != syscall.RT_SCOPE_UNIVERSE || addr.flags != ifaPermanent|ifaNoPrefixRoute {
		return greConflict("verified GRE inner IPv4 address changed")
	}
	return nil
}

func inventorySNATCandidate(link *inventoryLink, addr greAddress) bool {
	first := addr.local.As4()[0]
	if !link.operUp || addr.scope != syscall.RT_SCOPE_UNIVERSE || addr.flags&ifaUnusable != 0 ||
		!nativeGREIPv4(addr.local) || first == 0 || first >= 240 {
		return false
	}
	// Restrict candidates to known Ethernet devices. Tunnel and unknown
	// devices still contribute occupied addresses to the inventory.
	if link.hardware != syscall.ARPHRD_ETHER {
		return false
	}
	switch link.kind {
	case "", "bond", "bridge", "dummy", "ifb", "ipvlan", "macvlan", "macvtap", "team", "veth", "vlan", "vrf":
		return true
	default:
		return false
	}
}

func (claims inventoryLinkClaims) resources() NativeGRELocalResources {
	result := NativeGRELocalResources{
		Addresses:    slices.AppendSeq([]netip.Addr{}, maps.Keys(claims.addresses)),
		Tunnels:      slices.AppendSeq([]NativeGRETunnelClaim{}, maps.Keys(claims.tunnels)),
		AssignedSNAT: []netip.Addr{},
	}
	slices.SortFunc(result.Addresses, netip.Addr.Compare)
	slices.SortFunc(result.Tunnels, func(a, b NativeGRETunnelClaim) int {
		return cmp.Or(a.LocalOuter.Compare(b.LocalOuter), a.RemoteOuter.Compare(b.RemoteOuter), cmp.Compare(a.Key, b.Key))
	})
	return result
}
