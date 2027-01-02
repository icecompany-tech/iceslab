package chain

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

const greProofLifetime = 30 * time.Second

type GREPhase string

const (
	GREPrepared  GREPhase = "prepared"
	GREProbed    GREPhase = "probed"
	GREActivated GREPhase = "activated"
)

// GREAttempt pins a pair of agent processes and a fresh coordinator attempt to
// one configured revision. Expected peer identity comes from authenticated
// orchestration, independently of the proof returned by the peer.
type GREAttempt struct {
	ID, LocalNode, PeerNode, PeerGeneration uuid.UUID
	Revision                                uint64
	Spec                                    GRESpec
	ValidUntil                              time.Time
}

type GREProof struct {
	Attempt, LocalNode, PeerNode, Generation uuid.UUID
	Phase                                    GREPhase
	Revision                                 uint64
	Spec                                     GRESpec
	ExpiresAt                                time.Time
}

// GREGate authorizes one GRE leg until deadline, including after agent loss.
// An external chain drawing must independently bind to the verified inner
// interface and address. A partial selection must be safe to block.
type GREGate interface {
	SelectGRE(ctx context.Context, path GREPath, deadline time.Time) error
	BlockGRE(ctx context.Context) error
}

// GREPeerConfirm must read the peer proof over authenticated control transport.
// It must check that the peer process still has the expected generation and
// that the proof was observed for this attempt. The incoming DTO alone is not
// authority for either fact.
type GREPeerConfirm func(context.Context, GREAttempt, GREPhase) (GREProof, error)

type GRECoordinator struct {
	manager    *GREManager
	gate       GREGate
	generation uuid.UUID
	now        func() time.Time
	mu         sync.Mutex
	epoch      uint64
	attempt    GREAttempt
	prepared   bool
	preparedTo time.Time
	local      GREProof
	activeTill time.Time
	selectedTo time.Time
	staged     *greRenewalStage
	renewed    GRERenewal
}

func NewGRECoordinator(manager *GREManager, gate GREGate) (*GRECoordinator, error) {
	generation, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("allocate GRE generation: %w", err)
	}
	return NewGRECoordinatorForGeneration(manager, gate, generation)
}

// NewGRECoordinatorForGeneration shares one boot identity across all link
// coordinators registered by the same agent process.
func NewGRECoordinatorForGeneration(manager *GREManager, gate GREGate, generation uuid.UUID) (*GRECoordinator, error) {
	if manager == nil || gate == nil || generation == uuid.Nil {
		return nil, fmt.Errorf("%w: missing GRE manager, gate or generation", ErrGREInvalid)
	}
	if fence, ok := gate.(*GREKernelGate); ok && fence.manager != manager {
		return nil, ErrGREConflict
	}
	return &GRECoordinator{manager: manager, gate: gate, generation: generation, now: time.Now}, nil
}

func (s GRESpec) Validate() error { return validateGRE(s) }

func (c *GRECoordinator) Generation() uuid.UUID { return c.generation }

func (c *GRECoordinator) close(ctx context.Context, cause error) error {
	c.epoch++
	c.local = GREProof{}
	c.activeTill = time.Time{}
	c.staged = nil
	c.renewed = GRERenewal{}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.gate.BlockGRE(closeCtx); err != nil {
		return errors.Join(cause, fmt.Errorf("block GRE selector: %w", err))
	}
	return cause
}

func (c *GRECoordinator) Prepare(ctx context.Context, attempt GREAttempt) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if attempt.ID == uuid.Nil || attempt.LocalNode == uuid.Nil || attempt.PeerNode == uuid.Nil ||
		attempt.PeerGeneration == uuid.Nil || attempt.PeerGeneration == c.generation ||
		attempt.LocalNode == attempt.PeerNode || attempt.Revision == 0 {
		return fmt.Errorf("%w: incomplete GRE attempt identity", ErrGREInvalid)
	}
	if err := validateGRE(attempt.Spec); err != nil {
		return err
	}
	now := c.now()
	if !attempt.ValidUntil.IsZero() && (!now.Before(attempt.ValidUntil) || attempt.ValidUntil.After(now.Add(greProofLifetime))) {
		return ErrGREUnverified
	}
	if c.attempt.ID != uuid.Nil {
		if attempt.Revision < c.attempt.Revision {
			return ErrGREStale
		}
		if (attempt.ID == c.attempt.ID && attempt != c.attempt) ||
			attempt.Spec.LinkID != c.attempt.Spec.LinkID ||
			(attempt.Revision == c.attempt.Revision && attempt != c.attempt) {
			return fmt.Errorf("%w: different intent for GRE attempt", ErrGREConflict)
		}
		if attempt == c.attempt && c.prepared && now.Before(c.preparedTo) {
			return nil
		}
	}
	state, err := c.manager.load()
	if err != nil {
		return err
	}
	if attempt.Revision <= state.RenewalFloor {
		return ErrGREStale
	}
	if err := c.close(ctx, nil); err != nil {
		return err
	}
	if c.attempt != attempt {
		c.preparedTo, c.selectedTo = time.Time{}, time.Time{}
	}
	c.attempt, c.prepared = attempt, false
	fence, _ := c.gate.(*GREKernelGate)
	if _, err := c.manager.prepare(ctx, attempt.Revision, attempt.Spec, fence); err != nil {
		return err
	}
	if c.preparedTo.IsZero() {
		c.preparedTo = c.proofExpiry(now)
	}
	if !c.now().Before(c.preparedTo) {
		return ErrGREUnverified
	}
	c.prepared = true
	return nil
}

func (c *GRECoordinator) proofExpiry(now time.Time) time.Time {
	deadline := now.Add(greProofLifetime)
	if !c.attempt.ValidUntil.IsZero() && c.attempt.ValidUntil.Before(deadline) {
		return c.attempt.ValidUntil
	}
	return deadline
}

func (c *GRECoordinator) proof(phase GREPhase, expires time.Time) GREProof {
	a := c.attempt
	return GREProof{Attempt: a.ID, LocalNode: a.LocalNode, PeerNode: a.PeerNode, Generation: c.generation,
		Phase: phase, Revision: a.Revision, Spec: a.Spec, ExpiresAt: expires}
}

func (c *GRECoordinator) Prepared(attemptID uuid.UUID, revision uint64) (GREProof, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if attemptID == uuid.Nil || c.attempt.ID != attemptID || c.attempt.Revision != revision {
		return GREProof{}, ErrGREStale
	}
	if !c.prepared || !c.now().Before(c.preparedTo) {
		return GREProof{}, ErrGREUnverified
	}
	return c.proof(GREPrepared, c.preparedTo), nil
}

// confirmPeer is called with c.mu held and releases it during the remote read.
// The other end can observe this end concurrently without locking both agents.
func (c *GRECoordinator) confirmPeer(ctx context.Context, phase GREPhase, confirm GREPeerConfirm) (GREProof, error) {
	attempt, epoch := c.attempt, c.epoch
	peer, err := func() (GREProof, error) {
		c.mu.Unlock()
		defer c.mu.Lock()
		return c.peerProof(ctx, attempt, phase, confirm)
	}()
	if c.epoch != epoch {
		return GREProof{}, ErrGREStale
	}
	return peer, err
}

func (c *GRECoordinator) peerProof(ctx context.Context, attempt GREAttempt, phase GREPhase, confirm GREPeerConfirm) (GREProof, error) {
	if confirm == nil {
		return GREProof{}, ErrGREUnverified
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	peer, err := confirm(ctx, attempt, phase)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return GREProof{}, fmt.Errorf("%w: peer confirmation: %w", ErrGREUnverified, err)
	}
	mirror := attempt.Spec
	mirror.OuterLocal, mirror.OuterPeer = mirror.OuterPeer, mirror.OuterLocal
	mirror.InnerLocal, mirror.InnerPeer = mirror.InnerPeer, mirror.InnerLocal
	now := c.now()
	if peer.Phase != phase || peer.Attempt != attempt.ID || peer.Revision != attempt.Revision || peer.Spec != mirror ||
		peer.LocalNode != attempt.PeerNode || peer.PeerNode != attempt.LocalNode ||
		peer.Generation != attempt.PeerGeneration || !now.Before(peer.ExpiresAt) ||
		peer.ExpiresAt.After(now.Add(greProofLifetime)) {
		return GREProof{}, fmt.Errorf("%w: peer proof does not match the current GRE attempt and phase", ErrGREUnverified)
	}
	return peer, nil
}

func (c *GRECoordinator) Probe(ctx context.Context, attemptID uuid.UUID, revision uint64, confirm GREPeerConfirm) (GREProof, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	attempt := c.attempt
	if attemptID == uuid.Nil || attempt.ID != attemptID || attempt.Revision != revision {
		return GREProof{}, ErrGREStale
	}
	if !c.prepared || !c.now().Before(c.preparedTo) {
		return GREProof{}, ErrGREUnverified
	}
	if !c.activeTill.IsZero() && !c.now().Before(c.activeTill) {
		if err := c.close(ctx, nil); err != nil {
			return GREProof{}, err
		}
	}
	peer, err := c.confirmPeer(ctx, GREPrepared, confirm)
	if err == ErrGREStale {
		return GREProof{}, err
	}
	if err != nil {
		return GREProof{}, c.close(ctx, err)
	}
	if _, err := c.manager.ProbeBound(ctx, attempt.Spec.LinkID, revision); err != nil {
		return GREProof{}, c.close(ctx, err)
	}
	now := c.now()
	if !now.Before(peer.ExpiresAt) || !now.Before(c.preparedTo) {
		return GREProof{}, c.close(ctx, ErrGREUnverified)
	}
	if !now.Before(c.local.ExpiresAt) {
		c.local = c.proof(GREProbed, c.proofExpiry(now))
	}
	return c.local, nil
}

func (c *GRECoordinator) Probed(attemptID uuid.UUID, revision uint64) (GREProof, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if attemptID == uuid.Nil || c.attempt.ID != attemptID || c.attempt.Revision != revision {
		return GREProof{}, ErrGREStale
	}
	if !c.now().Before(c.local.ExpiresAt) {
		return GREProof{}, ErrGREUnverified
	}
	return c.local, nil
}

func (c *GRECoordinator) Activate(ctx context.Context, local GREProof, confirm GREPeerConfirm) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	attempt := c.attempt
	if local.Attempt == uuid.Nil || local.Attempt != attempt.ID || local.Revision != attempt.Revision ||
		local.Generation != c.generation {
		return ErrGREStale
	}
	local.ExpiresAt = local.ExpiresAt.UTC()
	current := c.local
	current.ExpiresAt = current.ExpiresAt.UTC()
	if current.Attempt != uuid.Nil && local != current {
		return ErrGREStale
	}
	if local != current || !c.now().Before(c.local.ExpiresAt) {
		return c.close(ctx, ErrGREUnverified)
	}

	peer, err := c.confirmPeer(ctx, GREProbed, confirm)
	if err == ErrGREStale || !c.local.ExpiresAt.Equal(local.ExpiresAt) {
		return ErrGREStale
	}
	if err != nil {
		return c.close(ctx, err)
	}
	deadline := c.local.ExpiresAt
	if peer.ExpiresAt.Before(deadline) {
		deadline = peer.ExpiresAt
	}
	if !c.selectedTo.IsZero() && c.selectedTo.Before(deadline) {
		deadline = c.selectedTo
	}
	path, err := c.manager.ProbeBound(ctx, attempt.Spec.LinkID, attempt.Revision)
	if err != nil {
		return c.close(ctx, err)
	}
	if !c.now().Before(deadline) {
		return c.close(ctx, ErrGREUnverified)
	}
	if deadline.Equal(c.activeTill) {
		return nil
	}
	if err := c.gate.SelectGRE(ctx, path, deadline); err != nil {
		return c.close(ctx, fmt.Errorf("select GRE path: %w", err))
	}
	c.activeTill = deadline
	c.selectedTo = deadline
	return nil
}

// Activated reports one end's selection. The controller must obtain this
// phase from both ends, and suspend the leg if either end fails.
func (c *GRECoordinator) Activated(attemptID uuid.UUID, revision uint64) (GREProof, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if attemptID == uuid.Nil || c.attempt.ID != attemptID || c.attempt.Revision != revision {
		return GREProof{}, ErrGREStale
	}
	if !c.now().Before(c.activeTill) {
		return GREProof{}, ErrGREUnverified
	}
	return c.proof(GREActivated, c.activeTill), nil
}

// VerifyActivated additionally requires a live kernel packet lease. A
// process-local selector cannot authorize an external sing-box drawing.
func (c *GRECoordinator) VerifyActivated(ctx context.Context, attemptID uuid.UUID, revision uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	gate, ok := c.gate.(*GREKernelGate)
	if !ok || attemptID == uuid.Nil || c.attempt.ID != attemptID || c.attempt.Revision != revision || !c.now().Before(c.activeTill) {
		return ErrGREUnverified
	}
	return gate.verifyActive(ctx)
}

// Suspend handles a current peer or path failure. Recovery needs a new local
// observation and a fresh authenticated peer confirmation.
func (c *GRECoordinator) Suspend(ctx context.Context, attemptID uuid.UUID, revision uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attempt.ID == uuid.Nil || c.attempt.ID != attemptID || c.attempt.Revision != revision {
		return ErrGREStale
	}
	return c.close(ctx, nil)
}

func (c *GRECoordinator) Withdraw(ctx context.Context, linkID uuid.UUID, revision uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attempt.ID != uuid.Nil && (c.attempt.Spec.LinkID != linkID || revision <= c.attempt.Revision) {
		return ErrGREStale
	}
	state, err := c.manager.load()
	if err != nil {
		return err
	}
	if revision <= state.RenewalFloor && (revision != state.Revision || state.Desired != nil) {
		return ErrGREStale
	}
	if err := c.close(ctx, nil); err != nil {
		return err
	}
	c.prepared = false
	return c.manager.Withdraw(ctx, linkID, revision)
}
