package nativegre

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const (
	iflaLinkNetNSID  = 37 // linux/if_link.h
	iflaPad          = 42 // linux/if_link.h
	iflaInfoKind     = 1  // IFLA_INFO_KIND
	iflaInfoData     = 2  // IFLA_INFO_DATA
	ifaFlags         = 8  // IFA_FLAGS in linux/if_addr.h
	ifaPermanent     = 0x80
	ifaNoPrefixRoute = 0x200
	ifaUnusable      = 0x08 | 0x20 | 0x40 // DADFAILED, DEPRECATED, TENTATIVE
)

// linux/if_tunnel.h. IFLAGS, OFLAGS, IKEY, OKEY, LOCAL and REMOTE are
// carried in network byte order. IFLA_GRE_LINK uses host byte order.
const (
	greLink = 1 + iota
	greIFlags
	greOFlags
	greIKey
	greOKey
	greLocal
	greRemote
	greTTL
	greTOS
	grePMTUDisc
	greEncapLimit
	greFlowInfo
	greFlags
	greEncapType
	greEncapFlags
	greEncapSPort
	greEncapDPort
	greCollectMetadata
	greIgnoreDF
	greFWMark
)

const greWireKey = 0x2000

func validGRETunnel(owner Owner, tunnel Tunnel) bool {
	inner := tunnel.LocalInner
	return tunnel.Name == tunnelName(owner.LinkID) && tunnel.Key != 0 &&
		tunnel.UnderlayIndex > 0 && tunnel.UnderlayIndex <= math.MaxInt32 &&
		nativeGREIPv4(tunnel.LocalOuter) && nativeGREIPv4(tunnel.RemoteOuter) &&
		tunnel.LocalOuter != tunnel.RemoteOuter && !inner.Contains(tunnel.LocalOuter) && !inner.Contains(tunnel.RemoteOuter) &&
		nativeGREIPv4(inner.Addr()) && nativeGREIPv4(tunnel.RemoteInner) && inner.Bits() == 31 &&
		inner.Contains(tunnel.RemoteInner) && inner.Addr() != tunnel.RemoteInner &&
		tunnel.MTU >= NativeGREMinMTU && tunnel.MTU <= NativeGREMaxMTU
}

// GRETunnelAlias is the exact IFLA_IFALIAS marker for the trusted link
// writer. It binds the full journal identity, owner and tunnel drawing.
// A label, even an exact one, cannot replace verification of the link.
func GRETunnelAlias(id JournalIdentity, owner Owner, tunnel Tunnel) (string, error) {
	if !id.valid() || !id.contains(owner.Slot) || !validOwner(owner.Slot, owner) || !validGRETunnel(owner, tunnel) {
		return "", ErrNativeGREInvalid
	}
	drawing := struct {
		Journal JournalIdentity
		Owner   Owner
		Tunnel  Tunnel
	}{id, owner, tunnel}
	data, err := json.Marshal(drawing)
	if err != nil {
		return "", ErrNativeGREInvalid
	}
	sum := sha256.Sum256(append([]byte("iceslab-nativegre-link-v1\x00"), data...))
	return "iceslab-nativegre:v1:" + hex.EncodeToString(sum[:]), nil
}

// NewLinuxOwnedGRETunnel binds the nftables verifier to the local generation
// and journal namespace. Its only kernel operations are RTM_GETLINK and
// RTM_GETADDR. It neither loads GRE support nor creates or changes links.
func NewLinuxOwnedGRETunnel(local Endpoint, id JournalIdentity) (OwnedGRETunnel, error) {
	if !id.valid() || local.Namespace != id.Namespace || local.NodeID != id.NodeID || local.Generation == uuid.Nil {
		return nil, ErrNativeGREInvalid
	}
	return func(ctx context.Context, owner Owner, tunnel Tunnel) (int, error) {
		if owner.Generation != local.Generation {
			return 0, ErrNativeGREConflict
		}
		alias, err := GRETunnelAlias(id, owner, tunnel)
		if err != nil {
			return 0, err
		}
		timeout, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		reader, err := openGRENetlink(timeout, local.Namespace)
		if err != nil {
			return 0, err
		}
		defer reader.close()
		return verifyGRETunnel(timeout, reader, tunnel, alias)
	}, nil
}

type greLinkReader interface {
	link(context.Context, string, int) (greLinkSnapshot, error)
	addresses(context.Context, int) ([]greAddress, error)
}

type greLinkSnapshot struct {
	hardware uint16
	index    int
	flags    uint32
	attrs    map[uint16][]byte
}

type greAddress struct {
	local, peer netip.Addr
	prefix      int
	scope       byte
	flags       uint32
}

func greConflict(reason string) error {
	return fmt.Errorf("%w: %s", ErrNativeGREConflict, reason)
}

func verifyGRETunnel(ctx context.Context, r greLinkReader, tunnel Tunnel, alias string) (int, error) {
	initial, err := r.link(ctx, tunnel.Name, 0)
	if err != nil {
		return 0, err
	}
	if err := checkGRELink(initial, tunnel, alias); err != nil {
		return 0, err
	}
	if err := checkGREInner(ctx, r, initial.index, tunnel); err != nil {
		return 0, err
	}
	if err := checkGREUnderlay(ctx, r, tunnel); err != nil {
		return 0, err
	}
	// Recheck the same index after reading addresses and the parent device.
	// An interface renamed or replaced while observing it has no receipt.
	confirmed, err := r.link(ctx, "", initial.index)
	if err != nil {
		return 0, err
	}
	if confirmed.index != initial.index {
		return 0, greConflict("GRE ifindex changed")
	}
	if err := checkGRELink(confirmed, tunnel, alias); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return initial.index, nil
}

func checkGRELink(link greLinkSnapshot, tunnel Tunnel, alias string) error {
	return checkGRELinkProjection(link, tunnel, alias, true)
}

func checkGRELinkProjection(link greLinkSnapshot, tunnel Tunnel, alias string, live bool) error {
	if err := checkGRELinkIdentity(link, tunnel); err != nil {
		return err
	}
	if err := checkGREOwnerMarker(link, alias); err != nil {
		return err
	}
	return checkGRELinkConfiguration(link, tunnel, live)
}

func checkGRELinkIdentity(link greLinkSnapshot, tunnel Tunnel) error {
	if link.index <= 0 || link.index == tunnel.UnderlayIndex {
		return greConflict("GRE link ifindex mismatch")
	}
	if !netlinkString(link.attrs[syscall.IFLA_IFNAME], tunnel.Name) {
		return greConflict("GRE link name mismatch")
	}
	return nil
}

func emptyGREOwnerMarker(link greLinkSnapshot) bool {
	raw, present := link.attrs[syscall.IFLA_IFALIAS]
	return !present || netlinkString(raw, "")
}

// ErrGRELinkUnmarked identifies an ambiguous link, including a possible
// interrupted exclusive creation. This is still a conflict. Name and tunnel
// material cannot establish ownership. Leave the device and fence intact.
var ErrGRELinkUnmarked = greConflict("GRE link owner marker missing")

func checkGREOwnerMarker(link greLinkSnapshot, alias string) error {
	if emptyGREOwnerMarker(link) {
		return ErrGRELinkUnmarked
	}
	if !netlinkString(link.attrs[syscall.IFLA_IFALIAS], alias) {
		return greConflict("GRE link owner marker mismatch")
	}
	return nil
}

func checkGRELinkConfiguration(link greLinkSnapshot, tunnel Tunnel, live bool) error {
	attrs := link.attrs
	info, err := parseGREAttrs(attrs[syscall.IFLA_LINKINFO], false)
	if err != nil || link.hardware != syscall.ARPHRD_IPGRE || !netlinkString(info[iflaInfoKind], "gre") {
		return greConflict("unexpected GRE link type")
	}
	if _, foreign := attrs[iflaLinkNetNSID]; foreign || link.flags&syscall.IFF_LOOPBACK != 0 ||
		live && !link.operational() || link.flags&syscall.IFF_POINTOPOINT == 0 ||
		!netlinkU32(attrs[syscall.IFLA_MTU], uint32(tunnel.MTU)) ||
		!optionalNetlinkU32(attrs, syscall.IFLA_LINK, uint32(tunnel.UnderlayIndex)) ||
		!optionalNetlinkU32(attrs, syscall.IFLA_MASTER, 0) {
		return greConflict("GRE link state, mtu or parent mismatch")
	}
	parameters, err := parseGREAttrs(info[iflaInfoData], false)
	if err != nil || !netlinkU32(parameters[greLink], uint32(tunnel.UnderlayIndex)) ||
		!bytes.Equal(parameters[greLocal], tunnel.LocalOuter.AsSlice()) ||
		!bytes.Equal(parameters[greRemote], tunnel.RemoteOuter.AsSlice()) ||
		!greKeyMatches(parameters[greIKey], tunnel.Key) || !greKeyMatches(parameters[greOKey], tunnel.Key) ||
		!greFlagsMatch(parameters[greIFlags]) || !greFlagsMatch(parameters[greOFlags]) ||
		!bytes.Equal(parameters[grePMTUDisc], []byte{1}) {
		return greConflict("GRE key, endpoints or PMTU mismatch")
	}
	for key, attr := range parameters {
		switch key {
		case greLink, greLocal, greRemote, greIFlags, greOFlags, greIKey, greOKey, grePMTUDisc:
		case greTTL, greTOS:
			if len(attr) != 1 {
				return greConflict("invalid GRE TTL or TOS")
			}
		case greIgnoreDF, greEncapLimit:
			if !zeroGREAttr(attr, 1) {
				return greConflict("unsupported GRE fragmentation behavior")
			}
		case greEncapType, greEncapFlags, greEncapSPort, greEncapDPort:
			if !zeroGREAttr(attr, 2) {
				return greConflict("unsupported GRE encapsulation")
			}
		case greFlowInfo, greFlags, greFWMark:
			if !zeroGREAttr(attr, 4) {
				return greConflict("unsupported GRE flow metadata")
			}
		case greCollectMetadata:
			return greConflict("GRE collect-metadata enabled")
		default:
			return greConflict("unknown GRE link parameter")
		}
	}
	return nil
}

func (link greLinkSnapshot) operational() bool {
	if _, foreign := link.attrs[iflaLinkNetNSID]; foreign ||
		link.flags&syscall.IFF_UP == 0 || link.flags&syscall.IFF_LOOPBACK != 0 {
		return false
	}
	state, provided := link.attrs[syscall.IFLA_OPERSTATE]
	// IF_OPER_UNKNOWN is legitimate for a configured tunnel.
	return !provided || len(state) == 1 && (state[0] == 0 || state[0] == 6)
}

func checkGREInner(ctx context.Context, r greLinkReader, index int, tunnel Tunnel) error {
	addresses, err := r.addresses(ctx, index)
	if err != nil {
		return err
	}
	if len(addresses) != 1 {
		return greConflict("GRE inner IPv4 address count")
	}
	addr := addresses[0]
	if addr.scope != syscall.RT_SCOPE_UNIVERSE || addr.prefix != 31 || addr.local != tunnel.LocalInner.Addr() ||
		addr.peer != addr.local && addr.peer != tunnel.RemoteInner ||
		addr.flags&(ifaPermanent|ifaNoPrefixRoute) != ifaPermanent|ifaNoPrefixRoute || addr.flags&ifaUnusable != 0 {
		return greConflict("GRE inner IPv4 address or flags mismatch")
	}
	return nil
}

func checkGREUnderlay(ctx context.Context, r greLinkReader, tunnel Tunnel) error {
	link, err := r.link(ctx, "", tunnel.UnderlayIndex)
	if err != nil {
		return err
	}
	mtu := link.attrs[syscall.IFLA_MTU]
	if link.index != tunnel.UnderlayIndex || !link.operational() || len(mtu) != 4 ||
		binary.NativeEndian.Uint32(mtu) < uint32(tunnel.MTU+nativeGREIPv4KeyedOverhead) {
		return greConflict("GRE underlay absent, down or MTU too small")
	}
	addresses, err := r.addresses(ctx, tunnel.UnderlayIndex)
	if err != nil {
		return err
	}
	matches := 0
	for _, addr := range addresses {
		if addr.local == tunnel.LocalOuter && addr.scope == syscall.RT_SCOPE_UNIVERSE && addr.flags&ifaUnusable == 0 {
			matches++
		}
	}
	if matches != 1 {
		return greConflict("GRE outer source not assigned on the underlay")
	}
	return nil
}

func netlinkString(raw []byte, expected string) bool {
	return len(raw) == len(expected)+1 && raw[len(raw)-1] == 0 && string(raw[:len(raw)-1]) == expected
}

func netlinkU32(raw []byte, expected uint32) bool {
	return len(raw) == 4 && binary.NativeEndian.Uint32(raw) == expected
}

func optionalNetlinkU32(attrs map[uint16][]byte, id uint16, expected uint32) bool {
	raw, present := attrs[id]
	return !present || netlinkU32(raw, expected)
}

func greKeyMatches(raw []byte, expected uint32) bool {
	return len(raw) == 4 && binary.BigEndian.Uint32(raw) == expected
}

func greFlagsMatch(raw []byte) bool {
	return len(raw) == 2 && binary.BigEndian.Uint16(raw) == greWireKey
}

func zeroGREAttr(raw []byte, size int) bool {
	return len(raw) == size && bytes.Count(raw, []byte{0}) == size
}
