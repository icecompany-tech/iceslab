package exitrights

import (
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
)

// LeaseState is deliberately narrower than a database status. Each transition
// is guarded by operation key and version; callers persist these values later.
type LeaseState string

const (
	LeaseReserved    LeaseState = "reserved"
	LeaseApplying    LeaseState = "applying"
	LeaseActive      LeaseState = "active"
	LeasePaused      LeaseState = "paused"
	LeaseWithdrawing LeaseState = "withdrawing"
	LeaseQuarantine  LeaseState = "quarantine"
	LeaseReleased    LeaseState = "released"
)

type LeaseSide string

const (
	LeaseSideEntry LeaseSide = "entry"
	LeaseSideExit  LeaseSide = "exit"
)

type LeaseRequest struct {
	OperationKey string
	Request      Request
	Candidate    Candidate
	Candidates   []Candidate
	TTL          time.Duration
	Quarantine   time.Duration
	Now          time.Time
}

type Lease struct {
	ID              string
	OperationKey    string
	Version         uint64
	State           LeaseState
	UserID          string
	SquadID         string
	PoolID          string
	Product         string
	Protocol        string
	CandidateID     string
	PublicIP        string
	ExternalIP      string
	ExpiresAt       time.Time
	QuarantineUntil time.Time
	Applied         map[LeaseSide]ApplyReceipt
	Cleaned         map[LeaseSide]CleanupReceipt

	request       Request
	resource      Candidate
	ttl           time.Duration
	quarantine    time.Duration
	requestDigest string
}

type ApplyReceipt struct {
	LeaseID      string
	OperationKey string
	Version      uint64
	Side         LeaseSide
	PublicIP     string
}

type ExternalIPProof struct {
	LeaseID      string
	OperationKey string
	Version      uint64
	PublicIP     string
}

type CleanupReceipt struct {
	LeaseID        string
	OperationKey   string
	Version        uint64
	Side           LeaseSide
	PublicIP       string
	SessionsClosed bool
	ForwardsClosed bool
	At             time.Time
}

type LeaseAction struct {
	LeaseID      string
	OperationKey string
	Version      uint64
	Now          time.Time
}

type LeaseManager struct {
	mu        sync.Mutex
	leases    map[string]Lease
	byKey     map[string]string
	resources map[string]map[string]struct{}
	nodes     map[string]map[string]struct{}
}

func NewLeaseManager() *LeaseManager {
	return &LeaseManager{leases: make(map[string]Lease), byKey: make(map[string]string), resources: make(map[string]map[string]struct{}), nodes: make(map[string]map[string]struct{})}
}

// A replay must still match the current catalog and the original lease terms.
func validateLeaseReplay(input LeaseRequest, lease Lease) error {
	candidate, err := validateReplayCandidate(input, lease)
	if err != nil {
		return err
	}
	if lease.State == LeaseReleased || lease.requestDigest != requestFingerprint(input.Request) ||
		lease.ttl != input.TTL || lease.quarantine != input.Quarantine ||
		lease.UserID != input.Request.UserID || lease.SquadID != input.Request.SquadID ||
		lease.PoolID != input.Request.PoolID || lease.Product != input.Request.Product || lease.Protocol != input.Request.Protocol {
		return ErrLeaseConflict
	}
	if _, ok := input.Request.priority(candidate); !ok {
		return ErrNoAccess
	}
	if !replayableLeaseState(lease.State) {
		return ErrLeaseConflict
	}
	if !input.Now.Before(lease.ExpiresAt) {
		return ErrExpired
	}
	return nil
}

func (m *LeaseManager) Reserve(input LeaseRequest) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if input.OperationKey == "" || input.Request.UserID == "" || input.Request.PoolID == "" || input.Request.Product == "" || input.TTL <= 0 || input.Quarantine <= 0 {
		return Lease{}, ErrInvalidRequest
	}
	if input.Now.IsZero() {
		input.Now = time.Now().UTC()
	}
	if existingID, ok := m.byKey[input.OperationKey]; ok {
		existing := m.leases[existingID]
		if err := validateLeaseReplay(input, existing); err != nil {
			// The in-memory API reports denied replays as conflicts.
			if errors.Is(err, ErrNoAccess) {
				return Lease{}, ErrLeaseConflict
			}
			return Lease{}, err
		}
		return cloneLease(existing), nil
	}
	candidate, err := chooseLeaseCandidate(input)
	if err != nil {
		return Lease{}, err
	}
	if candidate.ID == "" || candidate.PublicIP == "" || candidate.NodeID == "" {
		return Lease{}, ErrInvalidRequest
	}
	candidate.PublicIP, err = canonicalPublicIP(candidate.PublicIP)
	if err != nil {
		return Lease{}, err
	}
	input.Candidate = candidate
	if _, ok := input.Request.priority(input.Candidate); !ok {
		return Lease{}, ErrNoAccess
	}
	resourceKey := input.Candidate.PublicIP
	if !candidateEligible(input.Candidate, m.resourceLoad(resourceKey), true) {
		if !input.Candidate.Healthy {
			return Lease{}, ErrUnavailable
		}
		return Lease{}, ErrUnconfirmed
	}
	owners := m.resources[resourceKey]
	if len(owners) != 0 && (input.Candidate.Scope == ScopePersonal || input.Candidate.Scope == ScopeDedicated) {
		return Lease{}, ErrLeaseConflict
	}
	for ownerID := range owners {
		owner := m.leases[ownerID]
		if owner.resource.Scope == ScopePersonal || owner.resource.Scope == ScopeDedicated {
			return Lease{}, ErrLeaseConflict
		}
	}
	nodeKey := nodeConflictKey(input.Candidate.NodeID)
	if nodeKey != "" {
		nodeOwners := m.nodes[nodeKey]
		if input.Candidate.Scope == ScopeDedicated && len(nodeOwners) != 0 {
			return Lease{}, ErrLeaseConflict
		}
		for ownerID := range nodeOwners {
			if m.leases[ownerID].resource.Scope == ScopeDedicated {
				return Lease{}, ErrLeaseConflict
			}
		}
	}
	if len(owners) >= input.Candidate.Capacity {
		return Lease{}, ErrCapacity
	}
	lease := Lease{
		ID: uuid.NewString(), OperationKey: input.OperationKey, Version: 1, State: LeaseReserved,
		UserID: input.Request.UserID, SquadID: input.Request.SquadID, PoolID: input.Request.PoolID, Product: input.Request.Product,
		Protocol: input.Request.Protocol, CandidateID: input.Candidate.ID, PublicIP: input.Candidate.PublicIP,
		ExpiresAt: input.Now.Add(input.TTL), Applied: make(map[LeaseSide]ApplyReceipt), Cleaned: make(map[LeaseSide]CleanupReceipt),
		request: cloneRequest(input.Request), resource: input.Candidate, ttl: input.TTL, quarantine: input.Quarantine, requestDigest: requestFingerprint(input.Request),
	}
	m.leases[lease.ID] = lease
	m.byKey[lease.OperationKey] = lease.ID
	if owners == nil {
		owners = make(map[string]struct{})
		m.resources[resourceKey] = owners
	}
	owners[lease.ID] = struct{}{}
	if nodeKey != "" {
		nodeOwners := m.nodes[nodeKey]
		if nodeOwners == nil {
			nodeOwners = make(map[string]struct{})
			m.nodes[nodeKey] = nodeOwners
		}
		nodeOwners[lease.ID] = struct{}{}
	}
	return cloneLease(lease), nil
}

func chooseLeaseCandidate(input LeaseRequest) (Candidate, error) {
	if len(input.Candidates) == 0 {
		return input.Candidate, nil
	}
	if input.Candidate.ID != "" {
		for _, candidate := range input.Candidates {
			if candidate.ID == input.Candidate.ID {
				return candidate, nil
			}
		}
		return Candidate{}, ErrLeaseConflict
	}
	maxPriority := 0
	var selected Candidate
	count := 0
	for _, candidate := range input.Candidates {
		priority, ok := input.Request.priority(candidate)
		if !ok {
			continue
		}
		if priority > maxPriority {
			maxPriority = priority
			selected = candidate
			count = 1
		} else if priority == maxPriority {
			count++
		}
	}
	if count != 1 {
		return Candidate{}, ErrLeaseConflict
	}
	return selected, nil
}

func (m *LeaseManager) Apply(receipt ApplyReceipt, now time.Time) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(receipt.LeaseID, receipt.OperationKey, receipt.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeaseReserved && lease.State != LeaseApplying {
		return Lease{}, ErrLeaseState
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !now.Before(lease.ExpiresAt) {
		return Lease{}, ErrExpired
	}
	if receipt.Side != LeaseSideEntry && receipt.Side != LeaseSideExit {
		return Lease{}, ErrInvalidRequest
	}
	if receipt.PublicIP != lease.PublicIP {
		return Lease{}, ErrIPMismatch
	}
	if prior, ok := lease.Applied[receipt.Side]; ok {
		if prior == receipt {
			return cloneLease(lease), nil
		}
		return Lease{}, ErrLeaseConflict
	}
	lease.Applied[receipt.Side] = receipt
	lease.State = LeaseApplying
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) ConfirmExternalIP(proof ExternalIPProof) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(proof.LeaseID, proof.OperationKey, proof.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeaseApplying || len(lease.Applied) != 2 {
		return Lease{}, ErrLeaseState
	}
	if proof.PublicIP != lease.PublicIP {
		lease.ExternalIP = ""
		m.leases[lease.ID] = lease
		return Lease{}, ErrIPMismatch
	}
	lease.ExternalIP = proof.PublicIP
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) Activate(action LeaseAction, now time.Time) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(action.LeaseID, action.OperationKey, action.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeaseApplying || len(lease.Applied) != 2 || lease.ExternalIP != lease.PublicIP {
		return Lease{}, ErrLeaseState
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !now.Before(lease.ExpiresAt) {
		return Lease{}, ErrExpired
	}
	lease.Version++
	lease.State = LeaseActive
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

// Reauthorize is the explicit boundary for an ACL/user change. It never
// silently keeps an old receipt valid: every successful reauthorization bumps
// the version, while a denial moves the lease into withdrawal immediately.
func (m *LeaseManager) Reauthorize(action LeaseAction, request Request) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(action.LeaseID, action.OperationKey, action.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeaseReserved && lease.State != LeaseApplying && lease.State != LeaseActive && lease.State != LeasePaused {
		return Lease{}, ErrLeaseState
	}
	if request.UserID != lease.UserID || request.PoolID != lease.PoolID || request.Product == "" {
		lease.Version++
		lease.State = LeaseWithdrawing
		lease.ExternalIP = ""
		lease.Applied = make(map[LeaseSide]ApplyReceipt)
		m.leases[lease.ID] = lease
		return cloneLease(lease), ErrNoAccess
	}
	if _, ok := request.priority(lease.resource); !ok {
		lease.Version++
		lease.State = LeaseWithdrawing
		lease.ExternalIP = ""
		lease.Applied = make(map[LeaseSide]ApplyReceipt)
		m.leases[lease.ID] = lease
		return cloneLease(lease), ErrNoAccess
	}
	lease.Version++
	lease.request = cloneRequest(request)
	lease.requestDigest = requestFingerprint(request)
	lease.SquadID = request.SquadID
	lease.Product = request.Product
	lease.Protocol = request.Protocol
	// A reauthorization changes the material identity even when the ACL still
	// permits it. No receipt from the previous material may authorize traffic.
	lease.Applied = make(map[LeaseSide]ApplyReceipt)
	lease.ExternalIP = ""
	if lease.State == LeaseApplying || lease.State == LeaseActive || lease.State == LeasePaused {
		lease.State = LeaseReserved
	}
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) Pause(action LeaseAction) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(action.LeaseID, action.OperationKey, action.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeaseActive {
		return Lease{}, ErrLeaseState
	}
	lease.Version++
	lease.State = LeasePaused
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) Resume(action LeaseAction, now time.Time) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(action.LeaseID, action.OperationKey, action.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeasePaused {
		return Lease{}, ErrLeaseState
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !now.Before(lease.ExpiresAt) {
		return Lease{}, ErrExpired
	}
	lease.Version++
	lease.State = LeaseActive
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) Renew(action LeaseAction, ttl time.Duration, now time.Time) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(action.LeaseID, action.OperationKey, action.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeaseActive && lease.State != LeasePaused || ttl <= 0 {
		return Lease{}, ErrLeaseState
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !now.Before(lease.ExpiresAt) {
		return Lease{}, ErrExpired
	}
	lease.Version++
	lease.ExpiresAt = now.Add(ttl)
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) Expire(action LeaseAction, now time.Time) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(action.LeaseID, action.OperationKey, action.Version)
	if err != nil {
		return Lease{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if now.Before(lease.ExpiresAt) {
		return Lease{}, ErrLeaseState
	}
	if lease.State != LeaseReserved && lease.State != LeaseApplying && lease.State != LeaseActive && lease.State != LeasePaused {
		return Lease{}, ErrLeaseState
	}
	lease.Version++
	lease.State = LeaseWithdrawing
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) Revoke(action LeaseAction) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(action.LeaseID, action.OperationKey, action.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State == LeaseWithdrawing {
		return cloneLease(lease), nil
	}
	if lease.State != LeaseReserved && lease.State != LeaseApplying && lease.State != LeaseActive && lease.State != LeasePaused {
		return Lease{}, ErrLeaseState
	}
	lease.Version++
	lease.State = LeaseWithdrawing
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) Cleanup(receipt CleanupReceipt) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(receipt.LeaseID, receipt.OperationKey, receipt.Version)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeaseWithdrawing {
		return Lease{}, ErrLeaseState
	}
	if receipt.Side != LeaseSideEntry && receipt.Side != LeaseSideExit || receipt.PublicIP != lease.PublicIP {
		return Lease{}, ErrInvalidRequest
	}
	if !receipt.SessionsClosed || !receipt.ForwardsClosed {
		return Lease{}, ErrCleanupIncomplete
	}
	if prior, ok := lease.Cleaned[receipt.Side]; ok {
		if sameCleanupReceipt(prior, receipt) {
			return cloneLease(lease), nil
		}
		return Lease{}, ErrLeaseConflict
	}
	at := receipt.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	receipt.At = at
	lease.Cleaned[receipt.Side] = receipt
	if len(lease.Cleaned) == 2 {
		latest := at
		for _, cleaned := range lease.Cleaned {
			if cleaned.At.After(latest) {
				latest = cleaned.At
			}
		}
		lease.QuarantineUntil = latest.Add(lease.quarantine)
		lease.Version++
		lease.State = LeaseQuarantine
	}
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func sameCleanupReceipt(left, right CleanupReceipt) bool {
	return left.LeaseID == right.LeaseID && left.OperationKey == right.OperationKey && left.Version == right.Version && left.Side == right.Side && left.PublicIP == right.PublicIP && left.SessionsClosed == right.SessionsClosed && left.ForwardsClosed == right.ForwardsClosed
}

// A store reload can rebuild the map from two incomplete or outdated
// rows. Only receipts for this withdrawal authorize freeing the resource.
func (l Lease) releaseDeadline() (time.Time, error) {
	if l.State != LeaseQuarantine || l.Version < 2 || len(l.Cleaned) != 2 || l.quarantine <= 0 || l.QuarantineUntil.IsZero() {
		return time.Time{}, ErrCleanupIncomplete
	}
	deadline := l.QuarantineUntil
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		r, ok := l.Cleaned[side]
		if !ok || r.Side != side || r.LeaseID != l.ID || r.OperationKey != l.OperationKey ||
			r.Version != l.Version-1 || r.PublicIP != l.PublicIP || !r.SessionsClosed || !r.ForwardsClosed || r.At.IsZero() {
			return time.Time{}, ErrCleanupIncomplete
		}
		due := r.At.Add(l.quarantine)
		// PostgreSQL stores timestamps at microsecond precision. If a
		// fractional interval was truncated, still wait its full duration.
		if l.QuarantineUntil.Before(due.Truncate(time.Microsecond)) {
			return time.Time{}, ErrCleanupIncomplete
		}
		if due.After(deadline) {
			deadline = due
		}
	}
	return deadline, nil
}

func (m *LeaseManager) Release(action LeaseAction) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease, err := m.checkedAction(action.LeaseID, action.OperationKey, action.Version)
	if err != nil {
		return Lease{}, err
	}
	deadline, err := lease.releaseDeadline()
	if err != nil {
		return Lease{}, err
	}
	now := action.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if now.Before(deadline) {
		return Lease{}, ErrLeaseState
	}
	lease.Version++
	lease.State = LeaseReleased
	delete(m.resources[lease.PublicIP], lease.ID)
	if lease.resource.NodeID != "" {
		delete(m.nodes[nodeConflictKey(lease.resource.NodeID)], lease.ID)
	}
	m.leases[lease.ID] = lease
	return cloneLease(lease), nil
}

func (m *LeaseManager) checkedAction(id, operationKey string, version uint64) (Lease, error) {
	lease, ok := m.leases[id]
	if !ok || lease.OperationKey != operationKey || lease.Version != version {
		return Lease{}, ErrLeaseStale
	}
	return lease, nil
}

func (m *LeaseManager) resourceLoad(resourceKey string) int { return len(m.resources[resourceKey]) }

func cloneRequest(request Request) Request {
	request.ACL.BaseProducts = cloneBoolMap(request.ACL.BaseProducts)
	request.ACL.GroupProducts = cloneBoolMap(request.ACL.GroupProducts)
	request.ACL.PersonalProducts = cloneBoolMap(request.ACL.PersonalProducts)
	request.ACL.DeniedProducts = cloneBoolMap(request.ACL.DeniedProducts)
	request.ACL.GroupResourceIDs = cloneBoolMap(request.ACL.GroupResourceIDs)
	request.ACL.PersonalIDs = cloneBoolMap(request.ACL.PersonalIDs)
	request.ACL.DedicatedNodeIDs = cloneBoolMap(request.ACL.DedicatedNodeIDs)
	return request
}

func cloneBoolMap(input map[string]bool) map[string]bool {
	if input == nil {
		return nil
	}
	output := make(map[string]bool, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func cloneLease(lease Lease) Lease {
	applied := make(map[LeaseSide]ApplyReceipt, len(lease.Applied))
	for side, receipt := range lease.Applied {
		applied[side] = receipt
	}
	lease.Applied = applied
	cleaned := make(map[LeaseSide]CleanupReceipt, len(lease.Cleaned))
	for side, receipt := range lease.Cleaned {
		cleaned[side] = receipt
	}
	lease.Cleaned = cleaned
	lease.request = cloneRequest(lease.request)
	return lease
}
