package exitrights

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"
)

// Assignments is a detached checkpoint ordered by the stable user/pool ID.
// It contains no grants. Restore must receive current authorization separately.
func (a *Allocator) Assignments() []Assignment {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sortedAssignments()
}

func (a *Allocator) sortedAssignments() []Assignment {
	rows := slices.Collect(maps.Values(a.assignments))
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows
}

// RestoreAllocator builds a new allocator without exposing partially checked
// assignments. Load counters are always derived from the rows. A changed
// weight is not a reason to move an existing customer.
func RestoreAllocator(candidates []Candidate, saved []Assignment, requests []Request) (*Allocator, error) {
	return restoreCheckpoint(candidates, saved, requests, nil, nil)
}

// RestoreAllocatorAfterLoss compares a trusted, confirmed catalog with a
// fresh inventory. Only formerly assigned shared addresses may be missing or
// unverified. Keep their old IPs reserved and ineligible until a fresh,
// independently confirmed inventory is loaded. Never infer a denied grant.
func RestoreAllocatorAfterLoss(previous, current []Candidate, saved []Assignment, requests []Request, revoked []Assignment, policies ...SharedPoolPolicy) (*Allocator, error) {
	prior, err := NewAllocator(previous)
	if err != nil {
		return nil, err
	}
	configured := make(map[string]bool)
	for _, policy := range policies {
		if configured[policy.PoolID] {
			return nil, ErrConflict
		}
		configured[policy.PoolID] = true
		current, err = withSharedLimits(current, policy.PoolID, policy.Defaults, policy.Overrides, prior.candidates)
		if err != nil {
			return nil, err
		}
	}
	for _, row := range saved {
		old, ok := prior.candidates[row.CandidateID]
		if !ok || old.NodeID == "" || !old.Confirmed || old.State != AddressConfirmed {
			return nil, ErrUnconfirmed
		}
		if prior.loads[old.ID] >= old.Capacity {
			return nil, ErrCapacity
		}
		prior.loads[old.ID]++
	}
	// Two failed observers can leave the address ID present without a
	// public IP. Reserve the old value solely for collision detection and
	// recovery. The complete identity check below still applies.
	current = slices.Clone(current)
	for i, c := range current {
		if c.PublicIP == "" && !c.Confirmed && c.State == AddressUnverified && prior.loads[c.ID] != 0 && c.Scope == ScopeShared {
			current[i].PublicIP = prior.candidates[c.ID].PublicIP
			current[i].Healthy = false
		}
	}
	fresh, err := NewAllocator(current)
	if err != nil {
		return nil, err
	}
	previousIPs := make(map[string]string, len(previous))
	for _, c := range previous {
		previousIPs[c.PublicIP] = c.ID
	}
	for _, c := range current {
		if owner, ok := previousIPs[c.PublicIP]; ok && owner != c.ID {
			return nil, ErrConflict
		}
		if old, ok := prior.candidates[c.ID]; ok && (old.NodeID != c.NodeID || old.PublicIP != c.PublicIP ||
			old.Scope != c.Scope || old.PoolID != c.PoolID || old.GroupID != c.GroupID || old.OwnerID != c.OwnerID) {
			return nil, ErrConflict
		}
	}
	isolated := make(map[string]bool)
	for _, row := range saved {
		old := prior.candidates[row.CandidateID]
		c, present := fresh.candidates[old.ID]
		if present && c.Confirmed && c.State == AddressConfirmed {
			continue
		}
		if old.Scope != ScopeShared || old.OwnerID != "" || (present && c.State != AddressUnverified && c.State != AddressConfirmed) {
			return nil, ErrUnconfirmed
		}
		if !present {
			c = old
		}
		c.Confirmed, c.Healthy, c.State = false, false, AddressUnverified
		fresh.candidates[c.ID] = c
		isolated[c.ID] = true
	}
	// Validate the merged catalog too: a missing address must not overlap
	// a newly dedicated node. No historical grant is restored by this merge.
	return restoreCheckpoint(slices.Collect(maps.Values(fresh.candidates)), saved, requests, revoked, isolated)
}

func restoreCheckpoint(candidates []Candidate, saved []Assignment, requests []Request, revoked []Assignment, isolated map[string]bool) (*Allocator, error) {
	a, err := NewAllocator(candidates)
	if err != nil {
		return nil, err
	}
	byKey, err := indexRequests(requests)
	if err != nil {
		return nil, err
	}
	removals, err := confirmedRevocations(revoked, byKey)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(saved))
	for _, row := range saved {
		if !validAssignmentKey(row.UserID, row.PoolID) || row.Product == "" {
			return nil, ErrInvalidRequest
		}
		key := row.UserID + "\x00" + row.PoolID
		c, ok := a.candidates[row.CandidateID]
		if !ok || ids[row.ID] || row.ID != stableAssignmentID(key) || row.PoolID != c.PoolID ||
			row.NodeID != c.NodeID || row.PublicIP != c.PublicIP || row.Scope != c.Scope || row.GroupID != c.GroupID {
			return nil, fmt.Errorf("%w: saved assignment identity", ErrConflict)
		}
		r, ok := byKey[key]
		if !ok || r.Product != row.Product {
			return nil, ErrNoAccess
		}
		ids[row.ID] = true
		if expected, revoking := removals[key]; revoking {
			if expected != row {
				return nil, ErrConflict
			}
			delete(removals, key)
			continue
		}
		if r.SquadID != row.SquadID {
			return nil, ErrNoAccess
		}
		priority, allowed := r.priority(c)
		if !allowed || priority != row.Priority || priority != a.maxPriority(r) {
			return nil, ErrNoAccess
		}
		if !isolated[c.ID] && (!c.Confirmed || c.State != AddressConfirmed) {
			return nil, ErrUnconfirmed
		}
		// Confirmed shared slots on a failed address are reservations,
		// not admissions. They must survive a restart before approval.
		if !c.Healthy && c.Scope != ScopeShared {
			return nil, ErrUnavailable
		}
		if a.loads[c.ID] >= c.Capacity {
			return nil, ErrCapacity
		}
		a.assignments[key] = row
		a.loads[c.ID]++
	}
	if len(removals) != 0 {
		return nil, ErrConflict
	}
	return a, nil
}

// RevokeSharedAssignments removes only the reviewed rows with a current,
// explicit product deny. A missing grant, changed slot or partial request
// cannot release capacity. Callers must preview again after any removal.
func (a *Allocator) RevokeSharedAssignments(expected []Assignment, requests []Request) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	byKey, err := indexRequests(requests)
	if err != nil {
		return err
	}
	removals, err := confirmedRevocations(expected, byKey)
	if err != nil {
		return err
	}
	for key, row := range removals {
		if a.assignments[key] != row {
			return ErrConflict
		}
	}
	for key, row := range removals {
		delete(a.assignments, key)
		a.loads[row.CandidateID]--
	}
	if len(removals) > 0 {
		a.revision++
	}
	return nil
}

func confirmedRevocations(expected []Assignment, requests map[string]Request) (map[string]Assignment, error) {
	removals := make(map[string]Assignment, len(expected))
	for _, row := range expected {
		key := row.UserID + "\x00" + row.PoolID
		if _, duplicate := removals[key]; duplicate {
			return nil, ErrConflict
		}
		r, ok := requests[key]
		// A deny follows the user and product after leaving a squad. The
		// exact old assignment (including its old squad) must still match.
		if !ok || row.Scope != ScopeShared || row.Priority != 1 || (row.GroupID != "" && row.GroupID != row.SquadID) ||
			row.Product != r.Product || !r.ACL.DeniedProducts[row.Product] {
			return nil, ErrNoAccess
		}
		removals[key] = row
	}
	return removals, nil
}

func indexRequests(requests []Request) (map[string]Request, error) {
	byKey := make(map[string]Request, len(requests))
	for _, r := range requests {
		if !validAssignmentKey(r.UserID, r.PoolID) || r.Product == "" {
			return nil, ErrInvalidRequest
		}
		key := r.UserID + "\x00" + r.PoolID
		if _, duplicate := byKey[key]; duplicate {
			return nil, fmt.Errorf("%w: duplicate request", ErrConflict)
		}
		byKey[key] = r
	}
	return byKey, nil
}

// SetSharedHealth stops new admissions on one exact resource. Existing slots
// stay reserved until release or a confirmed recovery. Health alone cannot
// change inventory confirmation or turn a private address into a shared one.
func (a *Allocator) SetSharedHealth(id, publicIP string, healthy bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	c, ok := a.candidates[id]
	if !ok || c.PublicIP != publicIP {
		return ErrConflict
	}
	if c.Scope != ScopeShared {
		return ErrNoAccess
	}
	if healthy && (!c.Confirmed || c.State != AddressConfirmed) {
		return ErrUnconfirmed
	}
	if c.Healthy != healthy {
		c.Healthy = healthy
		a.candidates[id] = c
		a.revision++
	}
	return nil
}

// SharedMove is a proposed replacement of one existing user/pool slot.
type SharedMove struct {
	Before, After Assignment
}

// SharedRecoveryPlan is local to one allocator and one revision. Discarding
// the preview cancels it without reserving or releasing capacity.
type SharedRecoveryPlan struct {
	owner    *Allocator
	revision uint64
	failedID string
	moves    []SharedMove
	grants   []string
}

// Moves returns an independent copy for review.
func (p SharedRecoveryPlan) Moves() []SharedMove { return slices.Clone(p.moves) }

// PreviewSharedRecovery requires one current request for every user of the
// failed address. Other users may be present but are never reassigned.
func (a *Allocator) PreviewSharedRecovery(failedID string, requests []Request) (SharedRecoveryPlan, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.previewSharedRecovery(failedID, requests)
}

func (a *Allocator) previewSharedRecovery(failedID string, requests []Request) (SharedRecoveryPlan, error) {
	failed, ok := a.candidates[failedID]
	if !ok || failed.Healthy {
		return SharedRecoveryPlan{}, ErrConflict
	}
	if failed.Scope != ScopeShared {
		return SharedRecoveryPlan{}, ErrNoAccess
	}
	byKey, err := indexRequests(requests)
	if err != nil {
		return SharedRecoveryPlan{}, err
	}
	plan := SharedRecoveryPlan{owner: a, revision: a.revision, failedID: failedID}
	loads := maps.Clone(a.loads)
	for _, row := range a.sortedAssignments() {
		if row.CandidateID != failedID {
			continue
		}
		r, ok := byKey[row.UserID+"\x00"+row.PoolID]
		if !ok || r.SquadID != row.SquadID || r.Product != row.Product || row.Scope != ScopeShared || row.Priority != 1 {
			return SharedRecoveryPlan{}, ErrNoAccess
		}
		priority, allowed := r.priority(failed)
		if !allowed || priority != row.Priority || priority != a.maxPriority(r) {
			return SharedRecoveryPlan{}, ErrNoAccess
		}
		c, found := a.selectCandidate(r, priority, loads, &failed)
		if !found {
			return SharedRecoveryPlan{}, ErrCapacity
		}
		next := row
		next.CandidateID, next.NodeID, next.PublicIP = c.ID, c.NodeID, c.PublicIP
		plan.moves = append(plan.moves, SharedMove{Before: row, After: next})
		plan.grants = append(plan.grants, requestFingerprint(r))
		loads[c.ID]++
	}
	return plan, nil
}

// ApplySharedRecovery rebuilds the entire plan with freshly supplied ACLs
// while holding the admission lock. No change is made on any failure.
func (a *Allocator) ApplySharedRecovery(plan SharedRecoveryPlan, requests []Request) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.validateSharedRecoveryLocked(plan, requests); err != nil {
		return err
	}
	if time.Now().Before(a.nextRecovery) {
		return ErrConflict
	}
	a.commitSharedMovesLocked(plan.moves)
	return nil
}

func (a *Allocator) validateSharedRecoveryLocked(plan SharedRecoveryPlan, requests []Request) error {
	if plan.owner != a || plan.revision != a.revision {
		return ErrConflict
	}
	current, err := a.previewSharedRecovery(plan.failedID, requests)
	if err != nil {
		return err
	}
	if !slices.Equal(current.moves, plan.moves) || !slices.Equal(current.grants, plan.grants) {
		return ErrConflict
	}
	return nil
}

func (a *Allocator) commitSharedMovesLocked(moves []SharedMove) {
	for _, move := range moves {
		row := move.After
		a.assignments[row.UserID+"\x00"+row.PoolID] = row
		a.loads[move.Before.CandidateID]--
		a.loads[row.CandidateID]++
	}
	if len(moves) > 0 {
		a.revision++
	}
}
