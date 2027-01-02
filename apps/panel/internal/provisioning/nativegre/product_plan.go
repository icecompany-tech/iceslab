package nativegre

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type ProductClass string

const (
	CommonProduct   ProductClass = "common"
	GeminiProduct   ProductClass = "gemini"
	PersonalProduct ProductClass = "personal"
)

type ProductIngress string

const (
	// AWGPeer selects the exact IPv4 address of an authorized AWG peer.
	AWGPeer ProductIngress = "awg_peer"
	// VLESSLocalSource selects an explicitly bound IPv4 source after the
	// client-facing VLESS ingress. The next hop is still native GRE.
	VLESSLocalSource ProductIngress = "vless_local_source"
)

var (
	ErrProductAssignment = errors.New("invalid or ambiguous native GRE product assignment")
	ErrProductTransfer   = errors.New("native GRE product transfer requires separate withdrawal")
	ErrProductEmpty      = errors.New("empty native GRE product set requires link withdrawal")
)

// ProductAssignment is a verified operator assignment. The caller resolves
// ownership and independently verifies the SNAT address before passing it here.
type ProductAssignment struct {
	ProductID uuid.UUID
	OwnerID   uuid.UUID
	Class     ProductClass
	Ingress   ProductIngress
	Policy    wire.NativeGREPolicy
}

// ProductPlan binds the projected GRE wire plan to the ownership information
// that is intentionally absent from that wire. Keep it alongside the current
// desired revision when planning an update.
type ProductPlan struct {
	wirePlan    wire.NativeGREPlan
	assignments []ProductAssignment
}

// WirePlan returns a defensive copy of the plan sent to both agents.
func (p ProductPlan) WirePlan() wire.NativeGREPlan {
	out := p.wirePlan
	out.Policies = slices.Clone(out.Policies)
	return out
}

// Assignments returns the product ownership associated with the projected rules.
func (p ProductPlan) Assignments() []ProductAssignment { return slices.Clone(p.assignments) }

// PlanProducts projects a complete desired set for one already approved
// tunnel. Pass the authoritative prior ProductPlan on updates, and exclude
// that link's own objects from the independent inventory. Reserve still
// checks the current journal under lock. This preview sends no operations.
func PlanProducts(pair wire.NativeGREPair, resources []wire.NativeGRELocalResources, journal []Record, tunnel wire.NativeGREPlan, desired []ProductAssignment, previous *ProductPlan, now time.Time) (ProductPlan, error) {
	if len(tunnel.Policies) != 0 || len(desired) > 3 {
		return ProductPlan{}, ErrProductAssignment
	}
	if len(desired) == 0 {
		return ProductPlan{}, ErrProductEmpty
	}
	ordered := slices.Clone(desired)
	for _, a := range ordered {
		if a.ProductID == uuid.Nil || a.OwnerID == uuid.Nil || productClassOrder(a.Class) == 0 ||
			(a.Ingress != AWGPeer && a.Ingress != VLESSLocalSource) || a.Policy.Source.Bits() != 32 {
			return ProductPlan{}, ErrProductAssignment
		}
	}
	slices.SortFunc(ordered, func(a, b ProductAssignment) int { return productClassOrder(a.Class) - productClassOrder(b.Class) })
	tunnel.Policies = make([]wire.NativeGREPolicy, 0, len(ordered))
	for i, a := range ordered {
		for _, b := range ordered[:i] {
			if a.Class == b.Class || a.ProductID == b.ProductID {
				return ProductPlan{}, ErrProductAssignment
			}
		}
		tunnel.Policies = append(tunnel.Policies, a.Policy)
	}
	if previous != nil {
		if err := checkProductTransition(*previous, tunnel, ordered); err != nil {
			return ProductPlan{}, err
		}
	}
	for _, row := range journal {
		if row.Plan.LinkID != tunnel.LinkID {
			continue
		}
		if previous == nil {
			return ProductPlan{}, ErrStaleRevision
		}
		digest, err := previous.wirePlan.Digest()
		if err != nil || digest != row.PlanSHA256 {
			return ProductPlan{}, ErrStaleRevision
		}
	}
	if err := ValidatePairPlan(pair, resources, journal, tunnel, now); err != nil {
		return ProductPlan{}, fmt.Errorf("validate native GRE product plan: %w", err)
	}
	return ProductPlan{wirePlan: tunnel, assignments: ordered}, nil
}

func productClassOrder(class ProductClass) int {
	switch class {
	case CommonProduct:
		return 1
	case GeminiProduct:
		return 2
	case PersonalProduct:
		return 3
	default:
		return 0
	}
}

func checkProductTransition(previous ProductPlan, next wire.NativeGREPlan, desired []ProductAssignment) error {
	old := previous.wirePlan
	if old.PairID != next.PairID || old.LinkID != next.LinkID ||
		old.Entry.NativeGREPairSide != next.Entry.NativeGREPairSide || old.Exit.NativeGREPairSide != next.Exit.NativeGREPairSide ||
		old.Entry.Inner != next.Entry.Inner || old.Exit.Inner != next.Exit.Inner || old.Key != next.Key || old.MTU != next.MTU {
		return ErrProductTransfer
	}
	if revisionNumber(next.Revision) < revisionNumber(old.Revision) {
		return ErrStaleRevision
	}
	if next.Revision == old.Revision {
		oldDigest, oldErr := old.Digest()
		newDigest, newErr := next.Digest()
		if oldErr != nil || newErr != nil || oldDigest != newDigest || !slices.Equal(previous.assignments, desired) {
			return ErrStaleRevision
		}
		return nil
	}
	if next.AttemptID == old.AttemptID {
		return ErrStaleRevision
	}
	for _, a := range desired {
		for _, b := range previous.assignments {
			if a.ProductID == b.ProductID {
				if a != b {
					return ErrProductTransfer
				}
				continue
			}
			// A removed product still owns its selector, SNAT and slots until
			// separate withdrawal. A successor cannot adopt them in place.
			if a.Class == b.Class || a.Policy.Source.Contains(b.Policy.SNAT) || b.Policy.Source.Contains(a.Policy.SNAT) ||
				a.Policy.Source.Overlaps(b.Policy.Source) || a.Policy.SNAT == b.Policy.SNAT ||
				a.Policy.EntryTable == b.Policy.EntryTable || a.Policy.EntryPriority == b.Policy.EntryPriority ||
				a.Policy.ExitTable == b.Policy.ExitTable || a.Policy.ExitPriority == b.Policy.ExitPriority {
				return ErrProductTransfer
			}
		}
	}
	return nil
}
