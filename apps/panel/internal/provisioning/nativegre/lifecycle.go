package nativegre

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func (c *Coordinator) admission(ctx context.Context, plan wire.NativeGREPlan) (Admission, error) {
	return c.admissionBefore(ctx, plan, nil)
}

func (c *Coordinator) admissionBefore(ctx context.Context, plan wire.NativeGREPlan, previous *Record) (Admission, error) {
	a, err := c.inspect(ctx, plan)
	// An obsolete caller is distinguished from a loss of rights only after
	// rechecking the independent pair, resources and both agent identities.
	if err != nil && err != ErrSupersededRequest {
		return Admission{}, fmt.Errorf("read current native GRE admission: %w", err)
	}
	if previous != nil && a.snapshots != nil {
		if err := a.projectReplacement(plan, *previous); err != nil {
			return Admission{}, err
		}
	}
	if err := plan.Validate(a.Pair, a.Resources, c.now()); err != nil {
		return Admission{}, fmt.Errorf("validate native GRE admission: %w", err)
	}
	if !a.Entry.NativeGREv1 || a.Entry.NodeID != plan.Entry.NodeID || a.Entry.Generation != plan.Entry.Generation ||
		!a.Exit.NativeGREv1 || a.Exit.NodeID != plan.Exit.NodeID || a.Exit.Generation != plan.Exit.Generation {
		return Admission{}, wire.ErrNativeGREUnready
	}
	return a, err
}

// projectReplacement only receives the predecessor loaded and checked by
// ApplyAfter under the current link lock. A revoked predecessor never
// exempts Managed objects. Only its exact closed reservation can be reused.
func (a *Admission) projectReplacement(plan wire.NativeGREPlan, previous Record) error {
	old := previous.Plan
	if old.Entry.Generation != plan.Entry.Generation || old.Exit.Generation != plan.Exit.Generation {
		return nil
	}
	var digest string
	var retained *Record
	switch {
	case previous.Status == Active && !previous.EntryRevoked && !previous.ExitRevoked:
		plan, digest = old, previous.PlanSHA256
	case canReuseRetained(plan, previous):
		var err error
		digest, err = plan.Digest()
		if err != nil {
			return fmt.Errorf("digest replacement native GRE plan: %w", err)
		}
		retained = &previous
	default:
		return nil
	}
	resources := make([]wire.NativeGRELocalResources, len(a.snapshots))
	for i, s := range a.snapshots {
		occupied, err := occupiedResources(s, plan, digest, retained)
		if err != nil {
			return err
		}
		resources[i] = occupied
	}
	a.Resources = resources
	return nil
}

func canReuseRetained(next wire.NativeGREPlan, previous Record) bool {
	old := previous.Plan
	return previous.Status == Revoked && previous.EntryRevoked && previous.ExitRevoked &&
		old.LinkID == next.LinkID && old.PairID == next.PairID && old.AttemptID != next.AttemptID &&
		revisionNumber(old.Revision) > 0 && revisionNumber(next.Revision) > revisionNumber(old.Revision) &&
		old.Entry == next.Entry && old.Exit == next.Exit && old.MTU == next.MTU && old.Key == next.Key &&
		slices.EqualFunc(old.Policies, next.Policies, func(a, b wire.NativeGREPolicy) bool {
			return a.Source == b.Source && a.SNAT == b.SNAT
		}) && verifyStoredDigest(previous) == nil
}

func (c *Coordinator) ready(ctx context.Context, r Record, activeSides ...Side) error {
	a, err := c.admission(ctx, r.Plan)
	if err != nil && err != ErrSupersededRequest {
		return err
	}
	now := c.now()
	if err := r.Plan.Ready(a.Pair, a.Resources, a.Entry, a.Exit, r.EntryProbe, r.ExitProbe, now); err != nil {
		return fmt.Errorf("verify native GRE probes: %w", err)
	}
	if len(activeSides) > 0 && !a.hasActivePermits(r, now, activeSides) {
		return fmt.Errorf("verify native GRE permits: %w", wire.ErrNativeGREUnready)
	}
	return err
}

func (c *Coordinator) replay(ctx context.Context, j Journal, r Record) (Result, error) {
	switch r.Status {
	case Active:
		if err := c.ready(ctx, r, Entry, Exit); err != nil {
			if err == ErrSupersededRequest {
				return Result{}, err
			}
			return Result{}, c.fail(ctx, j, &r, err)
		}
		return r.result(), nil
	case Applying, Revoking:
		return Result{}, c.fail(ctx, j, &r, ErrWithdrawn)
	case Revoked:
		return Result{}, ErrWithdrawn
	default:
		return Result{}, ErrStaleRevision
	}
}

func (c *Coordinator) install(ctx context.Context, j Journal, r *Record, approval Admission, predecessor *Record) error {
	if err := j.Reserve(ctx, *r, approval, c.now); err != nil {
		return fmt.Errorf("journal native GRE intent: %w", err)
	}
	if err := c.stages(ctx, r, predecessor); err != nil {
		return c.fail(ctx, j, r, err)
	}
	r.Status = Active
	if err := j.Save(ctx, *r); err != nil {
		return c.fail(ctx, j, r, fmt.Errorf("journal native GRE activation: %w", err))
	}
	// Approval and agent identity can change while the durable write is in
	// progress. Recheck both before reporting the revision active.
	if err := c.ready(ctx, *r, Entry, Exit); err != nil {
		return c.fail(ctx, j, r, err)
	}
	if err := c.beforePhase(ctx, r.Plan); err != nil {
		return c.fail(ctx, j, r, err)
	}
	return nil
}

func (c *Coordinator) stages(ctx context.Context, r *Record, predecessor *Record) error {
	ctx, cancel := context.WithTimeout(ctx, r.Plan.ValidUntil.Sub(c.now()))
	defer cancel()
	if _, err := c.admissionBefore(ctx, r.Plan, predecessor); err != nil {
		return err
	}
	for _, side := range []Side{Exit, Entry} {
		if err := c.beforePhase(ctx, r.Plan); err != nil {
			return err
		}
		plan := r.Plan
		plan.Policies = slices.Clone(plan.Policies)
		fence := r.fence(side)
		ack, err := c.transport.Prepare(ctx, PrepareRequest{Fence: fence, Plan: plan})
		if err := checkReceipt(fence, ack, err); err != nil {
			return fmt.Errorf("prepare native GRE %s: %w", side, err)
		}
	}

	exitProbe, err := c.probe(ctx, *r, Exit)
	if err != nil {
		return err
	}
	entryProbe, err := c.probe(ctx, *r, Entry)
	if err != nil {
		return err
	}
	r.EntryProbe, r.ExitProbe = entryProbe, exitProbe
	var exitCommitted *Fence
	for _, side := range []Side{Exit, Entry} {
		var activeSides []Side
		if side == Entry {
			activeSides = []Side{Exit}
		}
		if err := c.ready(ctx, *r, activeSides...); err != nil {
			return err
		}
		if err := c.beforePhase(ctx, r.Plan); err != nil {
			return err
		}
		request := CommitRequest{
			Fence: r.fence(side), EntryProbe: copyProbe(entryProbe), ExitProbe: copyProbe(exitProbe),
			ExitCommitted: exitCommitted,
		}
		ack, err := c.transport.Commit(ctx, request)
		if err := checkReceipt(request.Fence, ack, err); err != nil {
			return fmt.Errorf("commit native GRE %s: %w", side, err)
		}
		if side == Exit {
			exitCommitted = &ack
		}
	}
	if err := c.beforePhase(ctx, r.Plan); err != nil {
		return err
	}
	return c.ready(ctx, *r, Entry, Exit)
}

func (c *Coordinator) beforePhase(ctx context.Context, plan wire.NativeGREPlan) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("native GRE phase context: %w", err)
	}
	now := c.now()
	if now.Before(plan.IssuedAt) || !now.Before(plan.ValidUntil) {
		return wire.ErrNativeGREUnready
	}
	return nil
}

func copyProbe(ack wire.NativeGREACK) wire.NativeGREACK {
	ack.Egress = slices.Clone(ack.Egress)
	return ack
}

func (c *Coordinator) probe(ctx context.Context, r Record, side Side) (wire.NativeGREACK, error) {
	if err := c.beforePhase(ctx, r.Plan); err != nil {
		return wire.NativeGREACK{}, err
	}
	ack, err := c.transport.Probe(ctx, r.fence(side))
	if err != nil {
		return wire.NativeGREACK{}, fmt.Errorf("probe native GRE %s: %w", side, err)
	}
	if len(ack.Egress) != len(r.Plan.Policies) {
		return wire.NativeGREACK{}, ErrReceipt
	}
	return copyProbe(ack), nil
}

func (c *Coordinator) fail(ctx context.Context, j Journal, r *Record, cause error) error {
	return errors.Join(cause, c.withdraw(ctx, j, r))
}

// withdraw makes the intent terminal before contacting agents. Even if the
// caller cancels or one agent fails, the other agent gets its own bounded RPC.
func (c *Coordinator) withdraw(ctx context.Context, j Journal, r *Record) error {
	// An apply can lose its caller after an agent already committed.
	return withdraw(context.WithoutCancel(ctx), j, r, c.transport)
}

func withdraw(ctx context.Context, j Journal, r *Record, agent revokeEndpoint) error {
	if r.Status == Revoked {
		return nil
	}
	const cleanupTimeout = 5 * time.Second
	persist := func() error {
		timeout, cancel := context.WithTimeout(ctx, cleanupTimeout)
		defer cancel()
		if err := j.Save(timeout, *r); err != nil {
			return fmt.Errorf("journal native GRE withdrawal: %w", err)
		}
		return nil
	}

	var failures []error
	if r.Status != Revoking {
		r.Status = Revoking
		r.EntryProbe, r.ExitProbe = wire.NativeGREACK{}, wire.NativeGREACK{}
		failures = append(failures, persist())
	}
	for _, side := range []Side{Entry, Exit} {
		confirmed := &r.EntryRevoked
		if side == Exit {
			confirmed = &r.ExitRevoked
		}
		if *confirmed {
			continue
		}
		if err := ctx.Err(); err != nil {
			failures = append(failures, fmt.Errorf("native GRE withdrawal deadline: %w", err))
			break
		}
		fence := r.fence(side)
		timeout, cancel := context.WithTimeout(ctx, cleanupTimeout)
		ack, err := agent.Revoke(timeout, fence)
		cancel()
		if err := checkReceipt(fence, ack, err); err != nil {
			failures = append(failures, fmt.Errorf("withdraw native GRE %s: %w", side, err))
			continue
		}
		*confirmed = true
		if r.EntryRevoked && r.ExitRevoked {
			r.Status = Revoked
		}
		failures = append(failures, persist())
	}
	return errors.Join(failures...)
}
