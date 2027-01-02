package exitrights

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type Scope string

const (
	ScopeShared    Scope = "shared"
	ScopeGroup     Scope = "group"
	ScopePersonal  Scope = "personal"
	ScopeDedicated Scope = "dedicated_node"
)

type Candidate struct {
	ID        string
	PoolID    string
	NodeID    string
	PublicIP  string
	Scope     Scope
	OwnerID   string
	GroupID   string
	Weight    int
	Capacity  int
	SoftLimit int
	Healthy   bool
	Confirmed bool
	State     AddressState
	// Derived exclusively from the current store snapshot. Never an operator input.
	DedicatedConflict bool `json:"-"`
}

type ACL struct {
	BaseProducts     map[string]bool
	GroupProducts    map[string]bool
	PersonalProducts map[string]bool
	DeniedProducts   map[string]bool
	GroupResourceIDs map[string]bool
	PersonalIDs      map[string]bool
	DedicatedNodeIDs map[string]bool
}

type Request struct {
	UserID   string
	SquadID  string
	PoolID   string
	Product  string
	Protocol string
	ACL      ACL
}

type Assignment struct {
	ID          string
	UserID      string
	SquadID     string
	PoolID      string
	Product     string
	CandidateID string
	NodeID      string
	Scope       Scope
	GroupID     string
	PublicIP    string
	Priority    int
}

type Allocator struct {
	mu           sync.Mutex
	candidates   map[string]Candidate
	assignments  map[string]Assignment
	loads        map[string]int
	revision     uint64
	nextRecovery time.Time
}

// SharedLimits counts unique assignments, across all protocols, in one pool.
type SharedLimits struct {
	Soft int
	Hard int
}

func (l SharedLimits) valid() bool {
	return l.Soft > 0 && l.Soft <= l.Hard
}

// WithSharedLimits returns a new catalog for NewAllocator or checkpoint
// restore. Overrides replace a whole pair, keyed by shared candidate ID.
// A misspelled, foreign or private ID must never silently inherit defaults.
func WithSharedLimits(catalog []Candidate, pool string, defaults SharedLimits, overrides map[string]SharedLimits) ([]Candidate, error) {
	return withSharedLimits(catalog, pool, defaults, overrides, nil)
}

// SharedPoolPolicy applies the same limits during recovery, even if an
// address with an explicit override is absent from the latest observation.
type SharedPoolPolicy struct {
	PoolID    string
	Defaults  SharedLimits
	Overrides map[string]SharedLimits
}

func withSharedLimits(catalog []Candidate, pool string, defaults SharedLimits, overrides map[string]SharedLimits, prior map[string]Candidate) ([]Candidate, error) {
	if pool == "" || !defaults.valid() {
		return nil, ErrInvalidRequest
	}
	updated := make([]Candidate, len(catalog))
	copy(updated, catalog)
	seen := make(map[string]bool)
	matched, targets := 0, 0
	for i, c := range updated {
		if c.ID == "" || seen[c.ID] {
			return nil, ErrConflict
		}
		seen[c.ID] = true
		if c.PoolID != pool || c.Scope != ScopeShared {
			continue
		}
		targets++
		limits := defaults
		if explicit, ok := overrides[c.ID]; ok {
			if !explicit.valid() {
				return nil, ErrInvalidRequest
			}
			limits = explicit
			matched++
		}
		updated[i].SoftLimit, updated[i].Capacity = limits.Soft, limits.Hard
	}
	// A lost IP has no new slot. Only its previously confirmed identity
	// can justify a dormant override. Never infer it from an unknown ID.
	for id, limits := range overrides {
		if seen[id] {
			continue
		}
		old, ok := prior[id]
		if !ok || old.PoolID != pool || old.Scope != ScopeShared || !old.Confirmed ||
			old.State != AddressConfirmed || old.NodeID == "" || !limits.valid() {
			return nil, ErrInvalidRequest
		}
		matched++
	}
	if targets == 0 {
		for _, old := range prior {
			if !seen[old.ID] && old.PoolID == pool && old.Scope == ScopeShared && old.Confirmed && old.State == AddressConfirmed && old.NodeID != "" {
				targets++
				break
			}
		}
	}
	if targets == 0 || matched != len(overrides) {
		return nil, ErrInvalidRequest
	}
	return updated, nil
}

// nodeConflictKey mirrors panel.exit_node_key. PostgreSQL accepts braces
// and optional hyphens after groups of four hex digits. Preserve every other
// legacy name verbatim. Only use this for exclusion, never for ACL lookups.
func nodeConflictKey(raw string) string {
	if len(raw) < 32 || len(raw) > 41 {
		return raw
	}
	s := raw
	if s[0] == '{' && s[len(s)-1] == '}' {
		s = s[1 : len(s)-1]
	}
	if len(s) == 36 {
		if id, err := uuid.Parse(s); err == nil {
			return id.String()
		}
	}
	for part := range strings.SplitSeq(s, "-") {
		if len(part) == 0 || len(part)%4 != 0 {
			return raw
		}
	}
	compact := strings.ReplaceAll(s, "-", "")
	if len(compact) == 32 {
		if id, err := uuid.Parse(compact); err == nil {
			return id.String()
		}
	}
	return raw
}

func NewAllocator(candidates []Candidate) (*Allocator, error) {
	a := &Allocator{candidates: make(map[string]Candidate, len(candidates)), assignments: make(map[string]Assignment), loads: make(map[string]int)}
	publicIPs := make(map[string]string, len(candidates))
	occupiedNodes := make(map[string]bool)
	for _, candidate := range candidates {
		if candidate.ID == "" || candidate.PoolID == "" || candidate.PublicIP == "" || candidate.Capacity <= 0 || candidate.Weight <= 0 {
			return nil, fmt.Errorf("%w: invalid candidate %q", ErrConflict, candidate.ID)
		}
		if candidate.SoftLimit < 0 || candidate.SoftLimit > candidate.Capacity ||
			(candidate.SoftLimit > 0 && candidate.Scope != ScopeShared) {
			return nil, fmt.Errorf("%w: invalid soft limit for candidate %q", ErrConflict, candidate.ID)
		}
		canonicalIP, err := canonicalPublicIP(candidate.PublicIP)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid public IP for candidate %q", ErrConflict, candidate.ID)
		}
		candidate.PublicIP = canonicalIP
		if candidate.Scope != ScopeShared && candidate.Scope != ScopeGroup && candidate.Scope != ScopePersonal && candidate.Scope != ScopeDedicated {
			return nil, fmt.Errorf("%w: invalid scope %q", ErrConflict, candidate.Scope)
		}
		if candidate.Scope == ScopeDedicated && candidate.NodeID == "" {
			return nil, fmt.Errorf("%w: dedicated candidate %q has no node", ErrConflict, candidate.ID)
		}
		if _, exists := a.candidates[candidate.ID]; exists {
			return nil, fmt.Errorf("%w: duplicate candidate %q", ErrConflict, candidate.ID)
		}
		if previous, exists := publicIPs[canonicalIP]; exists {
			return nil, fmt.Errorf("%w: public IP %s is already candidate %s", ErrConflict, canonicalIP, previous)
		}
		if candidate.NodeID != "" {
			node := nodeConflictKey(candidate.NodeID)
			dedicated := candidate.Scope == ScopeDedicated
			if previousDedicated, taken := occupiedNodes[node]; taken && (previousDedicated || dedicated) {
				return nil, fmt.Errorf("%w: overlapping dedicated node for candidate %s", ErrConflict, candidate.ID)
			}
			occupiedNodes[node] = dedicated
		}
		publicIPs[canonicalIP] = candidate.ID
		a.candidates[candidate.ID] = candidate
	}
	return a, nil
}

func (a *Allocator) Assign(request Request) (Assignment, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if !validAssignmentKey(request.UserID, request.PoolID) || request.Product == "" {
		return Assignment{}, ErrInvalidRequest
	}
	key := request.UserID + "\x00" + request.PoolID
	maxPriority := a.maxPriority(request)
	if existing, ok := a.assignments[key]; ok {
		candidate, candidateOK := a.candidates[existing.CandidateID]
		priority, permitted := request.priority(candidate)
		if !candidateOK {
			return Assignment{}, ErrConflict
		}
		if !permitted {
			// Only a changed squad can replace a now-ineligible shared
			// slot. Never demote a private, dedicated or group grant.
			if candidate.Scope != ScopeShared || candidate.GroupID == "" || candidate.GroupID != existing.SquadID ||
				request.SquadID == existing.SquadID || request.Product != existing.Product ||
				maxPriority != 1 || !candidateEligible(candidate, a.loads[candidate.ID], false) {
				return Assignment{}, ErrNoAccess
			}
		}
		if priority == maxPriority && candidateEligible(candidate, a.loads[candidate.ID], false) {
			existing.SquadID = request.SquadID
			existing.Product = request.Product
			existing.Priority = priority
			if existing != a.assignments[key] {
				a.assignments[key] = existing
				a.revision++
			}
			return existing, nil
		}
		// An ordinary retry must not bypass approval for moving a failed
		// shared address. A distinct, higher-tier purchase is still allowed.
		if candidate.Scope == ScopeShared && priority == maxPriority {
			return Assignment{}, ErrUnavailable
		}
		// A higher-priority request must not receive the old lower-priority
		// resource. The old assignment is removed only after a new resource
		// has been selected, so a failed request does not corrupt the lease.
	}
	selected, ok := a.selectCandidate(request, maxPriority, a.loads, nil)
	if !ok {
		return Assignment{}, a.refusal(request)
	}
	if existing, ok := a.assignments[key]; ok && existing.CandidateID != selected.ID {
		if a.loads[existing.CandidateID] > 0 {
			a.loads[existing.CandidateID]--
		}
	}
	assignment := Assignment{
		ID: stableAssignmentID(key), UserID: request.UserID, SquadID: request.SquadID, PoolID: request.PoolID,
		Product: request.Product, CandidateID: selected.ID, PublicIP: selected.PublicIP, Priority: maxPriority,
		NodeID: selected.NodeID, Scope: selected.Scope, GroupID: selected.GroupID,
	}
	a.assignments[key] = assignment
	a.loads[selected.ID]++
	a.revision++
	return assignment, nil
}

func (a *Allocator) Release(request Request) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	if !validAssignmentKey(request.UserID, request.PoolID) {
		return false
	}
	key := request.UserID + "\x00" + request.PoolID
	assignment, ok := a.assignments[key]
	if !ok {
		return false
	}
	delete(a.assignments, key)
	a.revision++
	if a.loads[assignment.CandidateID] > 0 {
		a.loads[assignment.CandidateID]--
	}
	return true
}

func (a *Allocator) Load(candidateID string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loads[candidateID]
}

// The stable assignment ID separates user and pool with one NUL byte.
func validAssignmentKey(user, pool string) bool {
	return user != "" && pool != "" && !strings.ContainsRune(user, 0) && !strings.ContainsRune(pool, 0)
}

func (a *Allocator) maxPriority(request Request) int {
	best := 0
	for _, candidate := range a.candidates {
		if priority, ok := request.priority(candidate); ok && priority > best {
			best = priority
		}
	}
	return best
}

// Normal admission and recovery use the same hard cap and weighted ordering.
// A replacement must remain within its original shared group.
func (a *Allocator) selectCandidate(request Request, priority int, loads map[string]int, failed *Candidate) (Candidate, bool) {
	var selected Candidate
	var score float64
	var aboveSoft bool
	for _, candidate := range a.candidates {
		if failed != nil && (candidate.ID == failed.ID || candidate.Scope != ScopeShared || candidate.GroupID != failed.GroupID) {
			continue
		}
		p, ok := request.priority(candidate)
		if !ok || p != priority || !candidateEligible(candidate, loads[candidate.ID], true) {
			continue
		}
		load := float64(loads[candidate.ID]) / float64(candidate.Weight)
		// Prefer a slot below the soft limit. When all eligible addresses
		// reach that limit, keep serving up to each address's hard cap.
		soft := candidate.SoftLimit > 0 && loads[candidate.ID] >= candidate.SoftLimit
		better := load < score || (load == score && candidate.ID < selected.ID)
		if selected.ID == "" || (aboveSoft && !soft) || (aboveSoft == soft && better) {
			selected, score, aboveSoft = candidate, load, soft
		}
	}
	return selected, selected.ID != ""
}

func (r Request) priority(candidate Candidate) (int, bool) {
	if candidate.PoolID != r.PoolID {
		return 0, false
	}
	if r.ACL.DeniedProducts[r.Product] {
		return 0, false
	}
	switch candidate.Scope {
	case ScopePersonal:
		if candidate.OwnerID != r.UserID || !r.ACL.PersonalProducts[r.Product] || !r.ACL.PersonalIDs[candidate.ID] {
			return 0, false
		}
		return 3, true
	case ScopeDedicated:
		if candidate.OwnerID != r.UserID || !r.ACL.PersonalProducts[r.Product] || !r.ACL.DedicatedNodeIDs[candidate.NodeID] {
			return 0, false
		}
		return 3, true
	case ScopeGroup:
		if candidate.GroupID != r.SquadID || !r.ACL.GroupProducts[r.Product] || !r.ACL.GroupResourceIDs[candidate.ID] {
			return 0, false
		}
		return 2, true
	case ScopeShared:
		if !r.ACL.BaseProducts[r.Product] || (candidate.GroupID != "" && candidate.GroupID != r.SquadID) {
			return 0, false
		}
		return 1, true
	default:
		return 0, false
	}
}

func (a *Allocator) refusal(request Request) error {
	maxPriority := a.maxPriority(request)
	if maxPriority == 0 {
		return ErrNoAccess
	}
	confirmed, healthy, capacity := false, false, false
	for _, candidate := range a.candidates {
		priority, ok := request.priority(candidate)
		if !ok || priority != maxPriority {
			continue
		}
		if !candidate.Confirmed || candidate.State != AddressConfirmed {
			continue
		}
		confirmed = true
		if !candidate.Healthy {
			continue
		}
		healthy = true
		if a.loads[candidate.ID] < candidate.Capacity {
			capacity = true
		}
	}
	switch {
	case !confirmed:
		return ErrUnconfirmed
	case !healthy:
		return ErrUnavailable
	case !capacity:
		return ErrCapacity
	default:
		return ErrNoAccess
	}
}

func stableAssignmentID(key string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("iceslab/exit-assignment/"+key)).String()
}

func candidateEligible(candidate Candidate, load int, requireCapacity bool) bool {
	if !candidate.Confirmed || candidate.State != AddressConfirmed || !candidate.Healthy {
		return false
	}
	return !requireCapacity || load < candidate.Capacity
}

func canonicalPublicIP(raw string) (string, error) {
	addr, err := netip.ParseAddr(raw)
	if err != nil || addr.String() != raw || !wire.IsPublicAddress(addr) {
		return "", ErrConflict
	}
	return addr.String(), nil
}
