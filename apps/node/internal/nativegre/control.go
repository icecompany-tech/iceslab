package nativegre

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/google/uuid"
)

type Admission struct {
	Plan        NativeGREPlan
	Pair        NativeGREPair
	Peer        NativeGRELocalResources
	Entry, Exit NativeGREAgent
}

// Inspect resolves the exact current plan and approval from the trusted
// coordinator and independent observations. It must never return request
// fields as proof of approval, identity, capabilities or inventory.
type Inspect func(context.Context, NativeGREFence) (Admission, error)

// ProbeBackend can exercise only isolated, explicitly scoped synthetic
// probes against the closed drawing. It must not open the user permit,
// mutate routes or report unobserved transport/address results.
type ProbeBackend interface {
	ProbeClosed(context.Context, Drawing) (NativeGREACK, error)
}

// Control is intended for calls authenticated as the coordinator on the
// existing pinned mTLS channel. Production does not register this adapter.
type Control struct {
	executor *Executor
	inspect  Inspect
	probes   ProbeBackend
}

func NewControl(executor *Executor, inspect Inspect, probes ProbeBackend) (*Control, error) {
	if executor == nil || executor.now == nil || inspect == nil || probes == nil {
		return nil, ErrNativeGREInvalid
	}
	return &Control{executor: executor, inspect: inspect, probes: probes}, nil
}

// Configured reports whether the internal adapter was constructed. It does
// not assert kernel readiness or authorize an individual plan.
func (c *Control) Configured() bool {
	return c != nil && c.executor != nil && c.inspect != nil && c.probes != nil
}

func (c *Control) Prepare(ctx context.Context, request NativeGREPrepareRequest) (NativeGREFence, error) {
	admission, _, err := c.admit(ctx, request.Fence)
	if err != nil {
		return NativeGREFence{}, err
	}
	if len(request.Plan.Policies) == 0 || len(request.Plan.Policies) > nativeGREMaxPolicies {
		return NativeGREFence{}, ErrNativeGREInvalid
	}
	digest, err := request.Plan.Digest()
	if err != nil || digest != request.Fence.PlanSHA256 {
		return NativeGREFence{}, ErrNativeGREInvalid
	}
	// The coordinator calls Prepare on exit first. This step stages with
	// both directions closed even if a caller misorders the two prepares.
	if _, err := c.executor.preparePlan(ctx, admission.Plan, admission.Pair, admission.Peer); err != nil {
		return NativeGREFence{}, err
	}
	return request.Fence, nil
}

func (c *Control) Probe(ctx context.Context, fence NativeGREFence) (NativeGREACK, error) {
	owner, err := c.parse(fence)
	if err != nil {
		return NativeGREACK{}, err
	}
	e := c.executor
	if _, busy := e.probing.LoadOrStore(owner.Slot, struct{}{}); busy {
		return NativeGREACK{}, ErrNativeGREConflict
	}
	defer e.probing.Delete(owner.Slot)
	if err := e.resetProbe(ctx, owner, fence.ValidUntil); err != nil {
		return NativeGREACK{}, err
	}

	// Inspection can read this same journal. Reacquire the lock and check the
	// owner again before measuring, without restoring an earlier proof.
	admission, _, err := c.admit(ctx, fence)
	if err != nil {
		return NativeGREACK{}, err
	}
	if err := ctx.Err(); err != nil {
		return NativeGREACK{}, err
	}
	unlock, err := e.journal.Lock(ctx, owner.Slot)
	if err != nil {
		return NativeGREACK{}, err
	}
	defer unlock()
	record, err := e.load(ctx, owner.Slot)
	if err != nil {
		return NativeGREACK{}, err
	}
	if record.Owner != owner || record.Phase != Prepared || !record.ValidUntil.Equal(fence.ValidUntil) || record.ProbeSHA != ([32]byte{}) || record.ProbeFence != (ProbeWitness{}) {
		return NativeGREACK{}, ErrNativeGREConflict
	}
	drawing, _, err := e.draw(ctx, owner, admission.Plan, admission.Pair, admission.Peer)
	if err != nil {
		return NativeGREACK{}, err
	}
	ack, witness, err := c.measureClosed(ctx, record, drawing)
	if err != nil {
		return NativeGREACK{}, err
	}
	agent, end := admission.Entry, admission.Plan.Entry
	if owner.Side == ExitSide {
		agent, end = admission.Exit, admission.Plan.Exit
	}
	now := e.now()
	if !now.Before(record.ValidUntil) || !admission.Plan.confirmed(agent, end, ack, fence.PlanSHA256, now) {
		return NativeGREACK{}, ErrNativeGREUnready
	}
	record.ProbeFence = witness
	record.ProbeSHA, err = probeSHA(ack)
	if err != nil {
		return NativeGREACK{}, err
	}
	if err := e.journal.Store(ctx, owner.Slot, record); err != nil {
		return NativeGREACK{}, errors.Join(err, e.rollback(ctx, record))
	}
	if err := ctx.Err(); err != nil || !e.now().Before(record.ValidUntil) {
		return NativeGREACK{}, errors.Join(ErrNativeGREUnready, err, e.rollback(ctx, record))
	}
	return ack, nil
}

func (c *Control) Commit(ctx context.Context, request NativeGRECommitRequest) (NativeGREFence, error) {
	admission, owner, err := c.admit(ctx, request.Fence)
	if err != nil {
		return NativeGREFence{}, err
	}
	localProbe := request.ExitProbe
	if owner.Side == EntrySide {
		exit := planFence(admission.Plan, ExitSide, request.Fence.PlanSHA256)
		if request.ExitCommitted == nil || !sameFence(*request.ExitCommitted, exit) {
			return NativeGREFence{}, ErrNativeGREUnready
		}
		localProbe = request.EntryProbe
	} else if request.ExitCommitted != nil {
		return NativeGREFence{}, ErrNativeGREInvalid
	}
	digest, err := probeSHA(localProbe)
	if err != nil {
		return NativeGREFence{}, err
	}
	proof := PairedProof{Entry: admission.Entry, Exit: admission.Exit, EntryACK: request.EntryProbe, ExitACK: request.ExitProbe}
	if err := c.executor.activatePlan(ctx, admission.Plan, admission.Pair, admission.Peer, proof, digest); err != nil {
		return NativeGREFence{}, err
	}
	return request.Fence, nil
}

func (c *Control) Revoke(ctx context.Context, fence NativeGREFence) (NativeGREFence, error) {
	owner, err := c.parse(fence)
	if err != nil {
		return NativeGREFence{}, err
	}
	e := c.executor
	unlock, err := e.journal.Lock(ctx, owner.Slot)
	if err != nil {
		return NativeGREFence{}, err
	}
	defer unlock()
	record, err := e.load(ctx, owner.Slot)
	if err != nil {
		return NativeGREFence{}, err
	}
	switch {
	case record.Owner.Revision > owner.Revision:
		// A higher record is only possible after the older effects were closed.
	case record.Owner == owner && record.ValidUntil.Equal(fence.ValidUntil):
		if record.Phase != Closed {
			err = e.rollback(ctx, record)
		}
	case record.Owner.Revision < owner.Revision && (record.Phase == 0 || record.Phase == Closed):
		// The revoke may arrive before a delayed prepare. Persist the fence.
		err = e.journal.Store(ctx, owner.Slot, Record{Owner: owner, ValidUntil: fence.ValidUntil, Phase: Closed})
	default:
		err = ErrNativeGREConflict
	}
	if err != nil {
		return NativeGREFence{}, err
	}
	return fence, nil
}

func (c *Control) parse(fence NativeGREFence) (Owner, error) {
	local := c.executor.local
	owner := Owner{Slot: Slot{Namespace: local.Namespace, NodeID: fence.NodeID, LinkID: fence.LinkID},
		Generation: fence.Generation, AttemptID: fence.AttemptID}
	switch fence.Side {
	case NativeGREEntry:
		owner.Side = EntrySide
	case NativeGREExit:
		owner.Side = ExitSide
	}
	if owner.NodeID != local.NodeID || owner.Side == 0 || fence.LinkID == uuid.Nil ||
		fence.AttemptID == uuid.Nil || fence.Generation == uuid.Nil || fence.ValidUntil.IsZero() ||
		!nativeGRERevision(fence.Revision) || len(fence.PlanSHA256) != 2*len(owner.Digest) {
		return Owner{}, ErrNativeGREInvalid
	}
	if _, err := hex.Decode(owner.Digest[:], []byte(fence.PlanSHA256)); err != nil ||
		owner.Digest == [32]byte{} || hex.EncodeToString(owner.Digest[:]) != fence.PlanSHA256 {
		return Owner{}, ErrNativeGREInvalid
	}
	owner.Revision, _ = strconv.ParseUint(fence.Revision, 10, 63)
	return owner, nil
}

func (c *Control) admit(ctx context.Context, fence NativeGREFence) (Admission, Owner, error) {
	owner, err := c.parse(fence)
	if err != nil {
		return Admission{}, Owner{}, err
	}
	e := c.executor
	if owner.Generation != e.local.Generation || !e.now().Before(fence.ValidUntil) {
		return Admission{}, Owner{}, ErrNativeGREUnready
	}
	admission, err := c.inspect(ctx, fence)
	if err != nil {
		return Admission{}, Owner{}, err
	}
	expected, side, err := e.identify(admission.Plan)
	if err != nil || owner != expected ||
		!sameFence(fence, planFence(admission.Plan, side, hex.EncodeToString(expected.Digest[:]))) ||
		!currentAgent(admission.Entry, admission.Plan.Entry) || !currentAgent(admission.Exit, admission.Plan.Exit) {
		return Admission{}, Owner{}, ErrNativeGREUnready
	}
	return admission, owner, nil
}

func currentAgent(agent NativeGREAgent, end NativeGREEnd) bool {
	return agent.NativeGREv1 && agent.NodeID == end.NodeID && agent.Generation == end.Generation
}

func planFence(plan NativeGREPlan, side Side, digest string) NativeGREFence {
	name, end := NativeGREEntry, plan.Entry
	if side == ExitSide {
		name, end = NativeGREExit, plan.Exit
	}
	return NativeGREFence{Side: name, NodeID: end.NodeID, Generation: end.Generation, LinkID: plan.LinkID,
		AttemptID: plan.AttemptID, Revision: plan.Revision, PlanSHA256: digest, ValidUntil: plan.ValidUntil}
}

func sameFence(left, right NativeGREFence) bool {
	return left.ValidUntil.Equal(right.ValidUntil) &&
		left.Side == right.Side && left.NodeID == right.NodeID && left.Generation == right.Generation &&
		left.LinkID == right.LinkID && left.AttemptID == right.AttemptID && left.Revision == right.Revision &&
		left.PlanSHA256 == right.PlanSHA256
}

func probeSHA(ack NativeGREACK) ([32]byte, error) {
	b, err := json.Marshal(ack)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(b), nil
}
