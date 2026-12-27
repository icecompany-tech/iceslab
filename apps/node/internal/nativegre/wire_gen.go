// Code generated from packages/contract/native_gre.go. DO NOT EDIT.

package nativegre

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
)

const (
	NativeGRELifetime          = 30 * time.Second
	NativeGREMinMTU            = 1280
	NativeGREMaxMTU            = 1472
	NativeGREProtocol          = 47
	nativeGREIPv4KeyedOverhead = 28
	nativeGREMaxPolicies       = 64
)

var (
	ErrNativeGREInvalid  = errors.New("invalid native GRE plan")
	ErrNativeGREConflict = errors.New("native GRE resource conflict")
	ErrNativeGREUnready  = errors.New("native GRE path not confirmed")
)

// NativeGREPair is an independently approved, directional pair of endpoints.
// The caller supplies the current approval and never takes it from the plan or ACK.
type NativeGREPair struct {
	ID       uuid.UUID         `json:"id"`
	Approved bool              `json:"approved"`
	Entry    NativeGREPairSide `json:"entry"`
	Exit     NativeGREPairSide `json:"exit"`
}

type NativeGREPairSide struct {
	NodeID uuid.UUID  `json:"nodeId"`
	Outer  netip.Addr `json:"outer"`
}

// NativeGREEnd pins an endpoint to the current agent process. Inner is its
// host address with a shared point-to-point prefix, e.g. 10.0.0.0/31.
type NativeGREEnd struct {
	NativeGREPairSide
	Generation uuid.UUID    `json:"generation"`
	Inner      netip.Prefix `json:"inner"`
}

// NativeGREPolicy selects IPv4 traffic by its original source before SNAT.
// The exit uses Source for the return path and SNAT as an exact IPv4 address.
type NativeGREPolicy struct {
	Source        netip.Prefix `json:"source"`
	SNAT          netip.Addr   `json:"snat"`
	EntryTable    uint32       `json:"entryTable"`
	EntryPriority uint32       `json:"entryPriority"`
	ExitTable     uint32       `json:"exitTable"`
	ExitPriority  uint32       `json:"exitPriority"`
}

// NativeGREPlan describes both ends of one native IPv4 forwarding path. The
// GRE key is a demultiplexing value. GRE provides no encryption or authentication.
type NativeGREPlan struct {
	PairID     uuid.UUID         `json:"pairId"`
	LinkID     uuid.UUID         `json:"linkId"`
	AttemptID  uuid.UUID         `json:"attemptId"`
	Revision   string            `json:"revision"`
	Entry      NativeGREEnd      `json:"entry"`
	Exit       NativeGREEnd      `json:"exit"`
	Key        uint32            `json:"key"`
	MTU        int               `json:"mtu"`
	IssuedAt   time.Time         `json:"issuedAt"`
	ValidUntil time.Time         `json:"validUntil"`
	Policies   []NativeGREPolicy `json:"policies"`
}

// NativeGRELocalResources is one node's independently inventoried claims,
// scoped to the routing namespace that the plan would use. Routes contain
// conflicting on-link or owned prefixes, excluding the ordinary default
// route and the exact existing objects the caller is authorized to replace.
// AssignedSNAT contains the exit's independently verified eligible addresses.
// Pass one inventory for each endpoint, even if it has no conflicts.
type NativeGRELocalResources struct {
	NodeID       uuid.UUID              `json:"nodeId"`
	Tunnels      []NativeGRETunnelClaim `json:"tunnels"`
	Routes       []netip.Prefix         `json:"routes"`
	Addresses    []netip.Addr           `json:"addresses"`
	SNAT         []netip.Addr           `json:"snat"`
	AssignedSNAT []netip.Addr           `json:"assignedSnat"`
	Tables       []uint32               `json:"tables"`
	Priorities   []uint32               `json:"priorities"`
}

type NativeGRETunnelClaim struct {
	LocalOuter  netip.Addr `json:"localOuter"`
	RemoteOuter netip.Addr `json:"remoteOuter"`
	Key         uint32     `json:"key"`
}

// NativeGREAgent is the current identity and explicit runtime capability
// obtained on an authenticated channel independently of the plan and ACKs.
type NativeGREAgent struct {
	NodeID      uuid.UUID
	Generation  uuid.UUID
	NativeGREv1 bool
}

// NativeGREACK records local checks and the observed egress for each source
// selector. The caller must obtain each ACK from that end over authenticated
// transport. An ACK cannot change or extend the plan's expiry.
type NativeGREACK struct {
	NodeID     uuid.UUID            `json:"nodeId"`
	Generation uuid.UUID            `json:"generation"`
	PlanSHA256 string               `json:"planSha256"`
	Revision   string               `json:"revision"`
	ObservedAt time.Time            `json:"observedAt"`
	OuterMTU   int                  `json:"outerMtu"`
	KernelGRE  bool                 `json:"kernelGre"`
	PeerRoute  bool                 `json:"peerRoute"`
	Protocol47 bool                 `json:"protocol47"`
	ReturnPath bool                 `json:"returnPath"`
	PMTUAndMSS bool                 `json:"pmtuAndMss"`
	Egress     []NativeGREEgressACK `json:"egress"`
}

type NativeGREEgressACK struct {
	Source netip.Prefix `json:"source"`
	SNAT   netip.Addr   `json:"snat"`
	TCP    bool         `json:"tcp"`
	UDP    bool         `json:"udp"`
	ICMP   bool         `json:"icmp"`
}

// Digest binds the exact ordered plan to both ACKs. It is an identifier for
// comparison on an authenticated channel, not a signature of the plan.
func (p NativeGREPlan) Digest() (string, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("%w: encode plan: %v", ErrNativeGREInvalid, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Validate checks the live approval, the finite permit and local conflicts.
// It must run before either endpoint is asked to prepare.
func (p NativeGREPlan) Validate(pair NativeGREPair, occupied []NativeGRELocalResources, now time.Time) error {
	if !pair.Approved || pair.ID == uuid.Nil || pair.ID != p.PairID ||
		pair.Entry != p.Entry.NativeGREPairSide || pair.Exit != p.Exit.NativeGREPairSide ||
		p.LinkID == uuid.Nil || p.AttemptID == uuid.Nil ||
		p.Entry.NodeID == uuid.Nil || p.Exit.NodeID == uuid.Nil || p.Entry.NodeID == p.Exit.NodeID ||
		p.Entry.Generation == uuid.Nil || p.Exit.Generation == uuid.Nil ||
		!nativeGRERevision(p.Revision) || p.Key == 0 || p.MTU < NativeGREMinMTU || p.MTU > NativeGREMaxMTU {
		return ErrNativeGREInvalid
	}
	if now.IsZero() || p.IssuedAt.IsZero() || now.Before(p.IssuedAt) ||
		!now.Before(p.ValidUntil) || p.ValidUntil.Sub(p.IssuedAt) > NativeGRELifetime {
		return ErrNativeGREInvalid
	}
	if !nativeGREIPv4(p.Entry.Outer) || !nativeGREIPv4(p.Exit.Outer) || p.Entry.Outer == p.Exit.Outer ||
		!nativeGREIPv4(p.Entry.Inner.Addr()) || !nativeGREIPv4(p.Exit.Inner.Addr()) ||
		p.Entry.Inner.Bits() != 31 || p.Entry.Inner.Masked() != p.Exit.Inner.Masked() || p.Entry.Inner.Addr() == p.Exit.Inner.Addr() {
		return ErrNativeGREInvalid
	}
	inner := p.Entry.Inner.Masked()
	if inner.Contains(p.Entry.Outer) || inner.Contains(p.Exit.Outer) {
		return ErrNativeGREConflict
	}
	if len(p.Policies) == 0 || len(p.Policies) > nativeGREMaxPolicies {
		return ErrNativeGREInvalid
	}
	for i, policy := range p.Policies {
		if !nativeGREIPv4(policy.Source.Addr()) || policy.Source.Bits() < 8 ||
			policy.Source != policy.Source.Masked() || !nativeGREIPv4(policy.SNAT) ||
			!nativeGRERoutingSlot(policy.EntryTable, policy.EntryPriority) ||
			!nativeGRERoutingSlot(policy.ExitTable, policy.ExitPriority) {
			return ErrNativeGREInvalid
		}
		if policy.Source.Overlaps(inner) || policy.Source.Contains(p.Entry.Outer) ||
			policy.Source.Contains(p.Exit.Outer) || policy.Source.Contains(policy.SNAT) ||
			inner.Contains(policy.SNAT) || policy.SNAT == p.Entry.Outer {
			return ErrNativeGREConflict
		}
		for _, prior := range p.Policies[:i] {
			if policy.Source.Overlaps(prior.Source) || policy.Source.Contains(prior.SNAT) ||
				prior.Source.Contains(policy.SNAT) || policy.SNAT == prior.SNAT ||
				policy.EntryTable == prior.EntryTable || policy.EntryPriority == prior.EntryPriority ||
				policy.ExitTable == prior.ExitTable || policy.ExitPriority == prior.ExitPriority {
				return ErrNativeGREConflict
			}
		}
	}
	entry, exit := 0, 0
	for _, local := range occupied {
		switch local.NodeID {
		case p.Entry.NodeID:
			entry++
			if p.conflicts(local, p.Entry, p.Exit, false) {
				return ErrNativeGREConflict
			}
		case p.Exit.NodeID:
			exit++
			if p.conflicts(local, p.Exit, p.Entry, true) {
				return ErrNativeGREConflict
			}
			for _, policy := range p.Policies {
				if !slices.Contains(local.AssignedSNAT, policy.SNAT) {
					return ErrNativeGREInvalid
				}
			}
		}
	}
	if entry != 1 || exit != 1 {
		return ErrNativeGREInvalid
	}
	return nil
}

func (p NativeGREPlan) conflicts(local NativeGRELocalResources, end, peer NativeGREEnd, exit bool) bool {
	key := NativeGRETunnelClaim{LocalOuter: end.Outer, RemoteOuter: peer.Outer, Key: p.Key}
	inner := end.Inner.Masked()
	if slices.Contains(local.Tunnels, key) || nativeGREOverlaps(inner, local) {
		return true
	}
	for _, policy := range p.Policies {
		table, priority := policy.EntryTable, policy.EntryPriority
		if exit {
			table, priority = policy.ExitTable, policy.ExitPriority
		}
		if nativeGREOverlaps(policy.Source, local) || slices.Contains(local.Tables, table) ||
			slices.Contains(local.Priorities, priority) || (exit && slices.Contains(local.SNAT, policy.SNAT)) {
			return true
		}
	}
	return false
}

func nativeGREOverlaps(prefix netip.Prefix, local NativeGRELocalResources) bool {
	return slices.ContainsFunc(local.Routes, prefix.Overlaps) ||
		slices.ContainsFunc(local.Addresses, prefix.Contains) ||
		slices.ContainsFunc(local.SNAT, prefix.Contains)
}

func nativeGREIPv4(addr netip.Addr) bool { return addr.Is4() && addr.IsGlobalUnicast() }

func nativeGRERoutingSlot(table, priority uint32) bool {
	// 253вЂ“255 are the built-in IPv4 tables and the kernel's default rules
	// have priorities 0, 32766 and 32767.
	return table >= 256 && priority > 0 && priority < 32766
}

func nativeGRERevision(s string) bool {
	n, err := strconv.ParseUint(s, 10, 63)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == s
}

// Ready checks both current, distinct agents and their ACKs for this exact
// revision, generations and plan. The caller supplies its current desired plan
// and enforces durable revision fencing. This pure check never opens the path.
func (p NativeGREPlan) Ready(pair NativeGREPair, occupied []NativeGRELocalResources, entry, exit NativeGREAgent, entryACK, exitACK NativeGREACK, now time.Time) error {
	if err := p.Validate(pair, occupied, now); err != nil {
		return err
	}
	digest, err := p.Digest()
	if err != nil {
		return err
	}
	if !p.confirmed(entry, p.Entry, entryACK, digest, now) || !p.confirmed(exit, p.Exit, exitACK, digest, now) {
		return ErrNativeGREUnready
	}
	return nil
}

func (p NativeGREPlan) confirmed(agent NativeGREAgent, end NativeGREEnd, ack NativeGREACK, digest string, now time.Time) bool {
	if !agent.NativeGREv1 || agent.NodeID != end.NodeID || agent.Generation != end.Generation ||
		ack.NodeID != end.NodeID || ack.Generation != end.Generation ||
		ack.PlanSHA256 != digest || ack.Revision != p.Revision ||
		ack.ObservedAt.Before(p.IssuedAt) || ack.ObservedAt.After(now) ||
		ack.OuterMTU < p.MTU+nativeGREIPv4KeyedOverhead ||
		!ack.KernelGRE || !ack.PeerRoute || !ack.Protocol47 || !ack.ReturnPath || !ack.PMTUAndMSS ||
		len(ack.Egress) != len(p.Policies) {
		return false
	}
	for _, policy := range p.Policies {
		if !slices.ContainsFunc(ack.Egress, func(e NativeGREEgressACK) bool {
			return e.Source == policy.Source && e.SNAT == policy.SNAT && e.TCP && e.UDP && e.ICMP
		}) {
			return false
		}
	}
	return true
}
