package chain

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// GRERenewal names one staged candidate even while the predecessor continues
// to forward. Its deadline and identity cannot change after reservation.
type GRERenewal struct {
	Attempt             GREAttempt
	PredecessorID       uuid.UUID
	PredecessorRevision uint64
}

type greRenewalStage struct {
	request GRERenewal
	probed  GREProof
}

func (c *GRECoordinator) renewalProof(attempt GREAttempt, phase GREPhase, expires time.Time) GREProof {
	return GREProof{Attempt: attempt.ID, LocalNode: attempt.LocalNode, PeerNode: attempt.PeerNode,
		Generation: c.generation, Phase: phase, Revision: attempt.Revision, Spec: attempt.Spec, ExpiresAt: expires}
}

func (c *GRECoordinator) StageRenewal(ctx context.Context, renewal GRERenewal) (GREProof, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	gate, ok := c.gate.(*GREKernelGate)
	if !ok {
		return GREProof{}, ErrGREUnsupported
	}
	incumbent, next, now := c.attempt, renewal.Attempt, c.now()
	if renewal.PredecessorID != incumbent.ID || renewal.PredecessorRevision != incumbent.Revision ||
		next.ID == uuid.Nil || next.ID == incumbent.ID || next.Revision <= incumbent.Revision ||
		next.LocalNode != incumbent.LocalNode || next.PeerNode != incumbent.PeerNode || next.PeerGeneration != incumbent.PeerGeneration ||
		next.Spec != incumbent.Spec || !now.Before(c.activeTill) || !next.ValidUntil.After(c.activeTill) ||
		next.ValidUntil.After(now.Add(greProofLifetime)) {
		return GREProof{}, ErrGREUnverified
	}
	if stage := c.staged; stage != nil && now.Before(stage.request.Attempt.ValidUntil) {
		if stage.request != renewal {
			return GREProof{}, ErrGREConflict
		}
		if err := gate.verifyActive(ctx); err != nil {
			return GREProof{}, err
		}
		return c.renewalProof(next, GREPrepared, next.ValidUntil), nil
	}
	if err := gate.reserveRenewal(ctx, incumbent, next); err != nil {
		return GREProof{}, err
	}
	c.staged = &greRenewalStage{request: renewal}
	return c.renewalProof(next, GREPrepared, next.ValidUntil), nil
}

// confirmRenewalPeer releases the coordinator lock during the control read.
// A withdrawal or another selection invalidates the observed candidate.
func (c *GRECoordinator) confirmRenewalPeer(ctx context.Context, renewal GRERenewal, phase GREPhase, confirm GREPeerConfirm) (GREProof, error) {
	stage, prior := c.staged, c.attempt
	if stage == nil || stage.request != renewal || !c.now().Before(c.activeTill) || !c.now().Before(renewal.Attempt.ValidUntil) {
		return GREProof{}, ErrGREStale
	}
	c.mu.Unlock()
	peer, err := c.peerProof(ctx, renewal.Attempt, phase, confirm)
	c.mu.Lock()
	if c.staged != stage || c.attempt != prior || !c.now().Before(c.activeTill) {
		return GREProof{}, ErrGREStale
	}
	return peer, err
}

func (c *GRECoordinator) ProbeRenewal(ctx context.Context, renewal GRERenewal, confirm GREPeerConfirm) (GREProof, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	peer, err := c.confirmRenewalPeer(ctx, renewal, GREPrepared, confirm)
	if err != nil {
		return GREProof{}, err
	}
	if _, err := c.manager.ProbeBound(ctx, c.attempt.Spec.LinkID, c.attempt.Revision); err != nil {
		return GREProof{}, err
	}
	deadline := renewal.Attempt.ValidUntil
	if peer.ExpiresAt.Before(deadline) {
		deadline = peer.ExpiresAt
	}
	if !c.now().Before(c.activeTill) || !deadline.After(c.activeTill) {
		return GREProof{}, ErrGREUnverified
	}
	if c.staged.probed.Phase == GREProbed {
		return c.staged.probed, nil
	}
	c.staged.probed = c.renewalProof(renewal.Attempt, GREProbed, deadline)
	return c.staged.probed, nil
}

// ActivateRenewal is called only while the runtime manager is holding the
// unchanged incumbent drawing. The phase proof is independent of that local
// drawing check. Only the verified atomic selector update extends traffic.
func (c *GRECoordinator) ActivateRenewal(ctx context.Context, renewal GRERenewal, confirm GREPeerConfirm) (GREProof, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	gate, ok := c.gate.(*GREKernelGate)
	if !ok {
		return GREProof{}, ErrGREUnsupported
	}
	if c.renewed == renewal && c.attempt == renewal.Attempt && renewal.Attempt.ID != uuid.Nil {
		if err := gate.verifyActive(ctx); err != nil {
			return GREProof{}, err
		}
		return c.renewalProof(c.attempt, GREActivated, c.activeTill), nil
	}
	if c.staged == nil || c.staged.request != renewal || c.staged.probed.Phase != GREProbed {
		return GREProof{}, ErrGREStale
	}
	peer, err := c.confirmRenewalPeer(ctx, renewal, GREProbed, confirm)
	if err != nil {
		return GREProof{}, err
	}
	deadline := c.staged.probed.ExpiresAt
	if peer.ExpiresAt.Before(deadline) {
		deadline = peer.ExpiresAt
	}
	if !deadline.Truncate(time.Second).After(c.activeTill.Truncate(time.Second)) || ctx.Err() != nil {
		return GREProof{}, ErrGREUnverified
	}
	if _, err := c.manager.ProbeBound(ctx, c.attempt.Spec.LinkID, c.attempt.Revision); err != nil {
		return GREProof{}, err
	}
	if started, err := gate.renew(ctx, c.attempt, renewal.Attempt, deadline); err != nil {
		if started {
			err = c.close(ctx, err)
		}
		return GREProof{}, err
	}
	c.epoch++
	c.attempt = renewal.Attempt
	c.preparedTo, c.activeTill, c.selectedTo = renewal.Attempt.ValidUntil, deadline, deadline
	c.local, c.staged, c.renewed = c.staged.probed, nil, renewal
	return c.renewalProof(c.attempt, GREActivated, deadline), nil
}
