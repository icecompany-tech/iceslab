package nativegre

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
)

type Side uint8

const (
	EntrySide Side = iota + 1
	ExitSide
)

// Slot is a link in one pinned network namespace. Namespace is a verified
// backend identity, not a path or a name taken from the wire.
type Slot struct {
	Namespace uint64
	NodeID    uuid.UUID
	LinkID    uuid.UUID
}

// Owner is the identity attached to every installed object. A matching name,
// key, table, or address alone never establishes ownership.
type Owner struct {
	Slot
	Side       Side
	Generation uuid.UUID
	AttemptID  uuid.UUID
	Revision   uint64
	Digest     [sha256.Size]byte
}

type Underlay struct {
	Interface int
	Source    netip.Addr
	Peer      netip.Addr
	MTU       int
}

// SelectorOrigin is obtained from local binding ownership. If Local is true,
// Interface is zero and Source must be an assigned host /32. Otherwise the
// selector is restricted to packets arriving on the indicated interface.
type SelectorOrigin struct {
	Source    netip.Prefix
	Interface int
	Local     bool
}

type Egress struct {
	Interface   int
	AssignedIPs []netip.Addr
}

// Observation comes from the local backend, never from the plan or peer ACK.
// Claims includes conflicting resources and excludes only exact owned objects
// authorized for this observation, per the wire contract. Token must cover the
// physical routing/ownership inputs rechecked by the netlink backend.
type Observation struct {
	Namespace     uint64
	Generation    uuid.UUID
	ObservedAt    time.Time
	Token         string
	Claims        NativeGRELocalResources
	OccupiedNames []string
	Underlay      Underlay
	Origins       []SelectorOrigin
	LocalSources  []netip.Addr
	Egress        Egress
	KernelGRE     bool
	Protocol47    bool
	IPv4Forward   bool
	ReversePathOK bool
}

type Tunnel struct {
	Name          string
	LocalOuter    netip.Addr
	RemoteOuter   netip.Addr
	LocalInner    netip.Prefix
	RemoteInner   netip.Addr
	UnderlayIndex int
	Key           uint32
	MTU           int
}

type RouteKind uint8

const (
	TunnelRoute RouteKind = iota + 1
	UnreachableRoute
)

type Route struct {
	Table       uint32
	Destination netip.Prefix
	Kind        RouteKind
	Via         netip.Addr
	Metric      uint32
}

// Rule matches packets before SNAT at entry or after conntrack DNAT on the
// uplink at exit. Ingress.Local is the local-output selector, not any ingress.
type Rule struct {
	Table, Priority uint32
	From, To        netip.Prefix
	Ingress         SelectorOrigin
}

type NetlinkPlan struct {
	Owner  Owner
	Tunnel Tunnel
	Rules  []Rule
	Routes []Route
}

type PacketPolicy struct {
	Source netip.Prefix
	Origin SelectorOrigin // entry only
	SNAT   netip.Addr     // exit only, exact source address
}

// FencePlan is a closed-by-default firewall projection. The fence matches
// selected traffic before any Direct path, and permits only TCP, UDP, ICMP
// through the named tunnel and interfaces while its kernel permit is alive.
// Replies require conntrack reply/related state and the reverse interface
// pair. Exit SNAT is scoped to the same original selector and uplink.
// TCPMSS applies to SYN in both directions. Related IPv4 fragmentation-needed
// messages must pass inside the permit; other protocols remain denied.
type FencePlan struct {
	Owner      Owner
	Side       Side
	Tunnel     Tunnel
	ExitUplink int
	Protocols  [3]uint8 // IP protocol numbers: TCP, UDP and ICMP
	TCPMSS     int
	Policies   []PacketPolicy
	ValidUntil time.Time
}

type Drawing struct {
	Netlink NetlinkPlan
	Fence   FencePlan
}

var defaultIPv4 = netip.PrefixFrom(netip.IPv4Unspecified(), 0)

// Compile validates both endpoint claims and returns the projection for the
// observed local end. The independent approval and peer claims are supplied
// by the caller over its trusted control plane.
func Compile(plan NativeGREPlan, pair NativeGREPair, local Observation, peer NativeGRELocalResources, now time.Time) (Drawing, error) {
	if err := plan.Validate(pair, []NativeGRELocalResources{local.Claims, peer}, now); err != nil {
		return Drawing{}, err
	}
	owner, side, end, remote, err := drawingIdentity(plan, local)
	if err != nil || peer.NodeID != remote.NodeID {
		return Drawing{}, ErrNativeGREInvalid
	}
	if err := checkLocalPath(plan, local, end, remote, now); err != nil {
		return Drawing{}, err
	}
	tunnel := Tunnel{
		Name: tunnelName(plan.LinkID), LocalOuter: end.Outer, RemoteOuter: remote.Outer,
		LocalInner: end.Inner, RemoteInner: remote.Inner.Addr(), UnderlayIndex: local.Underlay.Interface,
		Key: plan.Key, MTU: plan.MTU,
	}
	if slices.Contains(local.OccupiedNames, tunnel.Name) {
		return Drawing{}, fmt.Errorf("%w: tunnel name occupied", ErrNativeGREConflict)
	}
	drawing := Drawing{
		Netlink: NetlinkPlan{Owner: owner, Tunnel: tunnel},
		Fence: FencePlan{Owner: owner, Side: side, Tunnel: tunnel, Protocols: [3]uint8{6, 17, 1},
			TCPMSS: plan.MTU - 40, ValidUntil: plan.ValidUntil},
	}
	if side == ExitSide {
		if local.Egress.Interface <= 0 {
			return Drawing{}, fmt.Errorf("%w: exit uplink unavailable", ErrNativeGREUnready)
		}
		drawing.Fence.ExitUplink = local.Egress.Interface
	}
	for _, policy := range plan.Policies {
		if err := appendProjection(&drawing, side, policy, local); err != nil {
			return Drawing{}, err
		}
	}
	return drawing, nil
}

func drawingIdentity(plan NativeGREPlan, local Observation) (Owner, Side, NativeGREEnd, NativeGREEnd, error) {
	var side Side
	var end, peer NativeGREEnd
	switch local.Claims.NodeID {
	case plan.Entry.NodeID:
		side, end, peer = EntrySide, plan.Entry, plan.Exit
	case plan.Exit.NodeID:
		side, end, peer = ExitSide, plan.Exit, plan.Entry
	default:
		return Owner{}, 0, end, peer, ErrNativeGREInvalid
	}
	if local.Namespace == 0 || local.Generation == uuid.Nil || local.Generation != end.Generation || !nativeGRERevision(plan.Revision) {
		return Owner{}, 0, end, peer, ErrNativeGREInvalid
	}
	revision, _ := strconv.ParseUint(plan.Revision, 10, 63)
	digest, err := plan.Digest()
	if err != nil {
		return Owner{}, 0, end, peer, err
	}
	owner := Owner{Slot: Slot{Namespace: local.Namespace, NodeID: end.NodeID, LinkID: plan.LinkID},
		Side: side, Generation: local.Generation, AttemptID: plan.AttemptID, Revision: revision}
	if _, err := hex.Decode(owner.Digest[:], []byte(digest)); err != nil {
		return Owner{}, 0, end, peer, ErrNativeGREInvalid
	}
	return owner, side, end, peer, nil
}

func checkLocalPath(plan NativeGREPlan, local Observation, end, remote NativeGREEnd, now time.Time) error {
	if local.Token == "" || local.ObservedAt.IsZero() || local.ObservedAt.After(now) || now.Sub(local.ObservedAt) >= NativeGRELifetime {
		return fmt.Errorf("%w: local inventory is stale", ErrNativeGREUnready)
	}
	path := local.Underlay
	if !local.KernelGRE || !local.Protocol47 || !local.IPv4Forward || !local.ReversePathOK || path.Interface <= 0 ||
		path.Source != end.Outer || path.Peer != remote.Outer || path.MTU < plan.MTU+nativeGREIPv4KeyedOverhead {
		return fmt.Errorf("%w: local forwarding, GRE underlay, reverse path or MTU", ErrNativeGREUnready)
	}
	return nil
}

func tunnelName(link uuid.UUID) string {
	sum := sha256.Sum256(link[:])
	return "ng" + hex.EncodeToString(sum[:6])
}

func appendProjection(d *Drawing, side Side, p NativeGREPolicy, local Observation) error {
	policy := PacketPolicy{Source: p.Source}
	var rule Rule
	dest := defaultIPv4
	if side == EntrySide {
		origin, err := selectorOrigin(local, p.Source)
		if err != nil {
			return err
		}
		policy.Origin = origin
		rule = Rule{Table: p.EntryTable, Priority: p.EntryPriority, From: p.Source, Ingress: origin}
	} else {
		if !slices.Contains(local.Egress.AssignedIPs, p.SNAT) {
			return fmt.Errorf("%w: SNAT address not assigned on the exit uplink", ErrNativeGREUnready)
		}
		policy.SNAT = p.SNAT
		dest = p.Source
		rule = Rule{Table: p.ExitTable, Priority: p.ExitPriority, To: p.Source, Ingress: SelectorOrigin{Interface: local.Egress.Interface}}
	}
	d.Fence.Policies = append(d.Fence.Policies, policy)
	d.Netlink.Rules = append(d.Netlink.Rules, rule)
	// The terminal route prevents RPDB fallback if the GRE route disappears.
	// Both routes are in the plan's dedicated policy table, never main.
	d.Netlink.Routes = append(d.Netlink.Routes,
		Route{Table: rule.Table, Destination: dest, Kind: TunnelRoute, Via: d.Netlink.Tunnel.RemoteInner, Metric: 10},
		Route{Table: rule.Table, Destination: defaultIPv4, Kind: UnreachableRoute, Metric: 32760},
	)
	return nil
}

func selectorOrigin(local Observation, source netip.Prefix) (SelectorOrigin, error) {
	var selected SelectorOrigin
	count := 0
	for _, candidate := range local.Origins {
		if candidate.Source == source {
			selected = candidate
			count++
		}
	}
	if count != 1 || selected.Local && (selected.Interface != 0 || source.Bits() != 32 ||
		!slices.Contains(local.LocalSources, source.Addr())) || !selected.Local && selected.Interface <= 0 {
		return SelectorOrigin{}, fmt.Errorf("%w: selector origin unconfirmed", ErrNativeGREUnready)
	}
	return selected, nil
}
