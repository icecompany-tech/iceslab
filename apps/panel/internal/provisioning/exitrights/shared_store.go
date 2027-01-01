package exitrights

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights/sqlcgen"
)

// SharedState is a reservation checkpoint. It carries no permission to publish
// an endpoint or admit a user on a node.
type SharedState struct {
	Revision    int64
	NextBatchAt time.Time
	Candidates  []Candidate
	Assignments []Assignment
}

type sharedTransaction struct {
	pool              string
	db                sqlcgen.DBTX
	q                 *sqlcgen.Queries
	state             SharedState
	allocator         *Allocator
	authorize         func(Request) error
	batchInterval     time.Duration
	inventoryDeadline time.Time
}

// Every mutation locks the pool before reading its catalog and assignments.
// The global catalog fence is needed only for changes to IP ownership. It
// must be acquired before the pool lock, even when creating the first pool.
func (s *Store) withSharedPool(ctx context.Context, pool string, configure bool, fn func(*sharedTransaction) error) (SharedState, error) {
	if pool == "" || strings.ContainsRune(pool, 0) {
		return SharedState{}, ErrInvalidRequest
	}
	tx, err := s.beginShared(ctx)
	if err != nil {
		return SharedState{}, fmt.Errorf("begin shared pool: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	p := &sharedTransaction{pool: pool, db: tx, q: sqlcgen.New(tx)}
	p.authorize = func(r Request) error {
		if s.verifyShared == nil {
			return ErrNoAccess
		}
		if r.PoolID != pool {
			return ErrInvalidRequest
		}
		if err := s.verifyShared(ctx, tx, r); err != nil {
			return fmt.Errorf("authorize shared slot: %w", err)
		}
		return nil
	}
	if configure {
		n, err := p.q.FenceExitCatalog(ctx)
		if err != nil {
			return SharedState{}, fmt.Errorf("fence shared catalog: %w", err)
		}
		if n != 1 {
			return SharedState{}, ErrConflict
		}
		if err := p.q.CreateSharedPool(ctx, pool); err != nil {
			return SharedState{}, fmt.Errorf("create shared pool: %w", err)
		}
	}
	if err := p.load(ctx); err != nil {
		return SharedState{}, err
	}
	if fn != nil {
		before := p.state
		if err := fn(p); err != nil {
			return SharedState{}, err
		}
		// Check against the original revision at the last possible point.
		// Waiting on membership or address locks must not extend freshness.
		if s.guardShared != nil {
			if err := s.guardShared(ctx, tx, before); err != nil {
				return SharedState{}, err
			}
		}
	}
	// Charge the cooldown at the final write, after ticket rotation and
	// the inventory guard. Time spent in those callbacks is not idle time.
	if p.batchInterval > 0 {
		at, err := p.q.FinishSharedBatch(ctx, sqlcgen.FinishSharedBatchParams{
			PoolID: p.pool, Revision: p.state.Revision, WaitMicros: p.batchInterval.Microseconds(),
		})
		if err != nil {
			return SharedState{}, fmt.Errorf("finish shared batch: %w", err)
		}
		p.state.NextBatchAt = at.UTC()
	}
	// A hook, claim lock or ticket rotation can consume the remainder of
	// the observation's TTL. This fence applies even without an HTTP guard.
	if !p.inventoryDeadline.IsZero() {
		now, err := p.q.SharedClock(ctx)
		if err != nil {
			return SharedState{}, fmt.Errorf("check shared inventory deadline: %w", err)
		}
		if !now.Before(p.inventoryDeadline) {
			return SharedState{}, ErrConflict
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return SharedState{}, fmt.Errorf("commit shared pool: %w", err)
	}
	return p.state, nil
}

func (p *sharedTransaction) load(ctx context.Context) error {
	header, err := p.q.LockSharedPool(ctx, p.pool)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnavailable
	}
	if err != nil {
		return fmt.Errorf("lock shared pool: %w", err)
	}
	candidates, err := p.q.ListSharedCandidates(ctx, p.pool)
	if err != nil {
		return fmt.Errorf("read shared catalog: %w", err)
	}
	state := SharedState{Revision: header.Revision, NextBatchAt: header.NextBatchAt.UTC(), Candidates: make([]Candidate, 0, len(candidates))}
	for _, row := range candidates {
		c := Candidate{ID: row.CandidateID, PoolID: p.pool, NodeID: row.NodeID, GroupID: row.GroupID, PublicIP: row.PublicIp,
			Scope: ScopeShared, Weight: int(row.Weight), Capacity: int(row.Capacity), SoftLimit: int(row.SoftLimit),
			Confirmed: row.Confirmed, Healthy: row.Healthy && !row.DedicatedConflict, State: AddressUnverified,
			DedicatedConflict: row.DedicatedConflict}
		if c.Confirmed {
			c.State = AddressConfirmed
		}
		if c.NodeID == "" || (c.Healthy && !c.Confirmed) || c.SoftLimit <= 0 {
			return ErrConflict
		}
		state.Candidates = append(state.Candidates, c)
	}
	a, err := NewAllocator(state.Candidates)
	if err != nil {
		return err
	}
	rows, err := p.q.ListSharedAssignments(ctx, p.pool)
	if err != nil {
		return fmt.Errorf("read shared slots: %w", err)
	}
	// Rebuild occupancy only. We do not synthesize grants for other users.
	for _, row := range rows {
		c, ok := a.candidates[row.CandidateID]
		if !ok || row.UserID == "" || row.Product == "" || c.GroupID != "" && c.GroupID != row.SquadID || a.loads[c.ID] >= c.Capacity {
			return ErrConflict
		}
		key := row.UserID + "\x00" + p.pool
		if _, duplicate := a.assignments[key]; duplicate {
			return ErrConflict
		}
		a.assignments[key] = Assignment{ID: stableAssignmentID(key), UserID: row.UserID, SquadID: row.SquadID, PoolID: p.pool, Product: row.Product,
			CandidateID: c.ID, NodeID: c.NodeID, PublicIP: c.PublicIP, Scope: ScopeShared, GroupID: c.GroupID, Priority: 1}
		a.loads[c.ID]++
	}
	state.Assignments = a.sortedAssignments()
	p.state, p.allocator = state, a
	return nil
}

func (p *sharedTransaction) advance(ctx context.Context, wait time.Duration) error {
	p.batchInterval = wait
	n, err := p.q.AdvanceSharedPool(ctx, sqlcgen.AdvanceSharedPoolParams{PoolID: p.pool, Revision: p.state.Revision, WaitMicros: wait.Microseconds()})
	if err != nil {
		return fmt.Errorf("advance shared revision: %w", err)
	}
	if n != 1 {
		return ErrConflict
	}
	return p.load(ctx)
}

func (s *Store) ReadSharedPool(ctx context.Context, pool string) (SharedState, error) {
	return s.withSharedPool(ctx, pool, false, nil)
}

// ClearSharedPool frees a detached catalog only after every slot was
// independently released. Acquire the ownership fence in normal catalog order.
func (s *Store) ClearSharedPool(ctx context.Context, pool string, expected int64) (SharedState, error) {
	if expected <= 0 {
		return SharedState{}, ErrInvalidRequest
	}
	return s.withSharedPool(ctx, pool, true, func(p *sharedTransaction) error {
		if p.state.Revision != expected {
			return ErrConflict
		}
		if len(p.state.Assignments) != 0 {
			return ErrUnavailable
		}
		if err := p.q.ClearSharedCandidates(ctx, pool); err != nil {
			return fmt.Errorf("release empty shared catalog: %w", err)
		}
		return p.advance(ctx, 0)
	})
}

func (s *Store) ConfigureSharedPool(ctx context.Context, pool string, expected int64, candidates []Candidate, requests []Request, policy SharedPoolPolicy) (SharedState, error) {
	if expected < 0 || policy.PoolID != pool || expected == 0 && len(candidates) == 0 {
		return SharedState{}, ErrInvalidRequest
	}
	return s.withSharedPool(ctx, pool, true, func(p *sharedTransaction) error {
		if p.state.Revision != expected {
			return ErrConflict
		}
		for _, c := range candidates {
			if c.Scope != ScopeShared || c.NodeID == "" || c.OwnerID != "" || c.PoolID != pool || c.DedicatedConflict || c.Weight > math.MaxInt32 {
				return ErrInvalidRequest
			}
			if !c.Confirmed || c.State != AddressConfirmed {
				// An unverified observation can only isolate a known, occupied slot.
				if c.Confirmed || c.State != AddressUnverified || p.allocator.loads[c.ID] == 0 {
					return ErrUnconfirmed
				}
			}
		}
		if err := p.checkRights(requests); err != nil {
			return err
		}
		prior := slices.Clone(p.state.Candidates)
		for i := range prior {
			// The stored identity originally came from a confirmed observation.
			// It may now be isolated. Only the NEW catalog can restore eligibility.
			prior[i].Confirmed, prior[i].State = true, AddressConfirmed
		}
		restored, err := RestoreAllocatorAfterLoss(prior, candidates, p.state.Assignments, requests, nil, policy)
		if err != nil {
			return err
		}
		if len(restored.candidates) == 0 && expected == 0 {
			return ErrInvalidRequest
		}
		if err := p.replaceCatalog(ctx, restored); err != nil {
			return err
		}
		return p.advance(ctx, 0)
	})
}

func (p *sharedTransaction) replaceCatalog(ctx context.Context, a *Allocator) error {
	// A catalog edit must not issue a new slot, even to the same user.
	// Occupied addresses may now be isolated by a dedicated claim.
	if !slices.Equal(p.state.Assignments, a.sortedAssignments()) {
		return ErrConflict
	}
	if err := p.q.ClearUnusedSharedCandidates(ctx, p.pool); err != nil {
		return fmt.Errorf("clear unused shared catalog: %w", err)
	}
	for _, c := range a.candidates {
		if c.Capacity > math.MaxInt32 || c.SoftLimit <= 0 {
			return ErrInvalidRequest
		}
		if a.loads[c.ID] > 0 {
			n, err := p.q.UpdateOccupiedSharedCandidate(ctx, sqlcgen.UpdateOccupiedSharedCandidateParams{
				PoolID: p.pool, CandidateID: c.ID, NodeID: c.NodeID, PublicIp: c.PublicIP, GroupID: c.GroupID,
				Weight: int32(c.Weight), Capacity: int32(c.Capacity), SoftLimit: int32(c.SoftLimit), Healthy: c.Healthy, Confirmed: c.Confirmed,
			})
			if err != nil {
				return fmt.Errorf("update occupied shared candidate: %w", err)
			}
			if n != 1 {
				return ErrConflict
			}
			continue
		}
		n, err := p.q.InsertSharedCandidate(ctx, sqlcgen.InsertSharedCandidateParams{
			PoolID: p.pool, CandidateID: c.ID, NodeID: c.NodeID, PublicIp: c.PublicIP, GroupID: c.GroupID,
			Weight: int32(c.Weight), Capacity: int32(c.Capacity), SoftLimit: int32(c.SoftLimit), Healthy: c.Healthy, Confirmed: c.Confirmed,
		})
		if err != nil && isUniqueViolation(err) {
			return ErrConflict
		}
		if err != nil {
			return fmt.Errorf("insert shared candidate: %w", err)
		}
		if n != 1 {
			return ErrLeaseConflict
		}
	}
	return nil
}

func (p *sharedTransaction) putRows(ctx context.Context, rows []Assignment) error {
	for _, row := range rows {
		err := p.q.PutSharedAssignment(ctx, sqlcgen.PutSharedAssignmentParams{PoolID: p.pool, UserID: row.UserID, SquadID: row.SquadID, Product: row.Product, CandidateID: row.CandidateID})
		if isUniqueViolation(err) || isReservationConflict(err) {
			return ErrConflict
		}
		if err != nil {
			return fmt.Errorf("write shared slot: %w", err)
		}
	}
	return nil
}

func (p *sharedTransaction) checkRights(requests []Request) error {
	for _, r := range requests {
		if err := p.authorize(r); err != nil {
			return err
		}
		// A shared-only catalog cannot satisfy a higher-tier entitlement.
		if r.ACL.PersonalProducts[r.Product] || r.ACL.GroupProducts[r.Product] {
			return ErrNoAccess
		}
	}
	return nil
}

func (s *Store) AssignShared(ctx context.Context, request Request) (Assignment, error) {
	row, _, err := s.AssignSharedState(ctx, request)
	return row, err
}

// AssignSharedState also returns the exact revision and catalog that committed.
func (s *Store) AssignSharedState(ctx context.Context, request Request) (Assignment, SharedState, error) {
	var result Assignment
	state, err := s.withSharedPool(ctx, request.PoolID, false, func(p *sharedTransaction) error {
		if err := p.checkRights([]Request{request}); err != nil {
			return err
		}
		row, err := p.allocator.Assign(request)
		if err != nil {
			return err
		}
		result = row
		if p.allocator.revision == 0 {
			return nil
		}
		if err := p.putRows(ctx, []Assignment{row}); err != nil {
			return err
		}
		return p.advance(ctx, 0)
	})
	if err != nil {
		return Assignment{}, SharedState{}, err
	}
	return result, state, nil
}

func (s *Store) RevokeShared(ctx context.Context, pool string, expected int64, revoked []Assignment, requests []Request) (SharedState, error) {
	if len(revoked) == 0 {
		return SharedState{}, ErrInvalidRequest
	}
	return s.withSharedPool(ctx, pool, false, func(p *sharedTransaction) error {
		if p.state.Revision != expected {
			return ErrConflict
		}
		for _, r := range requests {
			if err := p.authorize(r); err != nil {
				return err
			}
		}
		if err := p.allocator.RevokeSharedAssignments(revoked, requests); err != nil {
			return err
		}
		// A neighbour can be isolated by an observed NAT collision. Do
		// not reinsert its slot or make it block an unrelated revocation.
		ids := make([]string, len(revoked))
		for i, row := range revoked {
			ids[i] = row.UserID
		}
		n, err := p.q.DeleteRevokedSharedAssignments(ctx, sqlcgen.DeleteRevokedSharedAssignmentsParams{PoolID: pool, UserIds: ids})
		if err != nil {
			return fmt.Errorf("delete revoked shared slots: %w", err)
		}
		if n != int64(len(ids)) {
			return ErrConflict
		}
		return p.advance(ctx, 0)
	})
}
