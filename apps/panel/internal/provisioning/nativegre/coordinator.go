// Package nativegre coordinates the native GRE lifecycle through authenticated
// agent adapters. The caller supplies current authorization and resource inventory.
package nativegre

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

var (
	// ErrSupersededRequest is an obsolete caller snapshot, not revocation of
	// the installed plan. It is only a no-op for an already active replay.
	ErrSupersededRequest = errors.New("native GRE request snapshot superseded")
	ErrStaleRevision     = errors.New("native GRE revision is stale or was reused")
	ErrWithdrawn         = errors.New("native GRE attempt was withdrawn")
	ErrReceipt           = errors.New("native GRE agent receipt does not match command")
)

type Side = wire.NativeGRESide

const (
	Entry = wire.NativeGREEntry
	Exit  = wire.NativeGREExit
)

type Fence = wire.NativeGREFence
type PrepareRequest = wire.NativeGREPrepareRequest
type CommitRequest = wire.NativeGRECommitRequest

// AgentTransport uses the authenticated endpoint named by each Fence. Prepare
// stages only owned objects with ordinary forwarding closed. Probe tests the
// staged path without opening it. Commit is idempotent and checks the exact
// deadline, generation and probes. Entry Commit also checks ExitCommitted.
// Agents must close locally at the deadline, and a successful Revoke is
// terminal for the exact revision even if a delayed Commit arrives later.
// Successful Prepare, Commit and Revoke return the exact applied Fence.
type AgentTransport interface {
	Prepare(context.Context, PrepareRequest) (Fence, error)
	Probe(context.Context, Fence) (wire.NativeGREACK, error)
	Commit(context.Context, CommitRequest) (Fence, error)
	Revoke(context.Context, Fence) (Fence, error)
}

type Admission struct {
	// Kept only for the locked preflight of a replacement. The normal
	// resource list always includes other attempts, including prior ones.
	snapshots   *[2]wire.NativeGREInventory
	Pair        wire.NativeGREPair
	Resources   []wire.NativeGRELocalResources
	Entry, Exit wire.NativeGREAgent
}

// Inspect reads current pair approval, authenticated agent facts and resource
// claims. The data must come from the control plane, independently of the plan
// and probe receipts. The caller must fence competing allocations, and each
// agent must independently reject conflicting ownership before applying.
type Inspect func(context.Context, wire.NativeGREPlan) (Admission, error)

type Status string

const (
	Applying Status = "applying"
	Active   Status = "active"
	Revoking Status = "revoking"
	Revoked  Status = "revoked"
)

// Record is the per-link high-water mark, including terminal tombstones. An
// interrupted Applying record is ambiguous and is resumed only by cleanup.
type Record struct {
	Plan         wire.NativeGREPlan
	PlanSHA256   string
	Status       Status
	EntryProbe   wire.NativeGREACK
	ExitProbe    wire.NativeGREACK
	EntryRevoked bool
	ExitRevoked  bool
}

// Journal is valid for the duration of Store.WithLink. Save is durable before
// it returns successfully, including when the caller later returns an error.
type Journal interface {
	Load(context.Context) (Record, bool, error)
	Reserve(context.Context, Record, Admission, func() time.Time) error
	Save(context.Context, Record) error
}

// Store serializes a whole operation for a link across workers. Its lock must
// stay held until the callback returns, even if the caller's context expires.
type Store interface {
	WithLink(context.Context, uuid.UUID, func(Journal) error) error
}

type Result struct {
	LinkID     uuid.UUID
	AttemptID  uuid.UUID
	Revision   string
	PlanSHA256 string
	ValidUntil time.Time
}

type Coordinator struct {
	store     Store
	transport AgentTransport
	inspect   Inspect
	now       func() time.Time
}

func New(store Store, transport AgentTransport, inspect Inspect, now func() time.Time) *Coordinator {
	return &Coordinator{store: store, transport: transport, inspect: inspect, now: now}
}

// Apply installs the current, explicitly requested plan. An exact replay of an
// active revision returns the same bounded result after rechecking admission.
// A higher revision is allowed only after the previous one is fully withdrawn.
// The caller must also verify that the requested revision is still desired.
func (c *Coordinator) Apply(ctx context.Context, plan wire.NativeGREPlan) (Result, error) {
	return c.apply(ctx, plan, nil)
}

// ApplyAfter requires an exact predecessor under the same journal lock as
// withdrawal. A zero receipt creates a link. An exact replay can only return
// the current still-authorized revision. A different attempt cannot replace
// a revision the caller never observed.
func (c *Coordinator) ApplyAfter(ctx context.Context, plan wire.NativeGREPlan, previous Result) (Result, error) {
	return c.apply(ctx, plan, &previous)
}

func (c *Coordinator) apply(ctx context.Context, plan wire.NativeGREPlan, previous *Result) (Result, error) {
	if c.inspect == nil {
		return Result{}, wire.ErrNativeGREUnready
	}
	if plan.LinkID == uuid.Nil || revisionNumber(plan.Revision) == 0 {
		return Result{}, wire.ErrNativeGREInvalid
	}
	plan.Policies = slices.Clone(plan.Policies)
	digest, err := plan.Digest()
	if err != nil {
		return Result{}, fmt.Errorf("digest native GRE plan: %w", err)
	}
	var result Result
	err = c.store.WithLink(ctx, plan.LinkID, func(j Journal) error {
		record, found, err := j.Load(ctx)
		if err != nil {
			return fmt.Errorf("load native GRE revision: %w", err)
		}
		if found {
			revision := revisionNumber(plan.Revision)
			current := revisionNumber(record.Plan.Revision)
			if revision < current || (revision == current && digest != record.PlanSHA256) ||
				plan.PairID != record.Plan.PairID || plan.Entry.NodeID != record.Plan.Entry.NodeID || plan.Exit.NodeID != record.Plan.Exit.NodeID {
				return ErrStaleRevision
			}
			if revision == current {
				result, err = c.replay(ctx, j, record)
				return err
			}
		}
		if previous != nil {
			if !found && *previous != (Result{}) {
				return ErrStaleRevision
			}
			if found && (record.Status != Active && record.Status != Revoked ||
				previous.LinkID != record.Plan.LinkID || previous.Revision != record.Plan.Revision ||
				previous.AttemptID != record.Plan.AttemptID || previous.PlanSHA256 != record.PlanSHA256 ||
				!previous.ValidUntil.Equal(record.Plan.ValidUntil) || plan.AttemptID == record.Plan.AttemptID) {
				return ErrStaleRevision
			}
		}
		var predecessor *Record
		if previous != nil && found {
			predecessor = &record
		}
		approval, err := c.admissionBefore(ctx, plan, predecessor)
		if err != nil {
			return err
		}
		if found && record.Status != Revoked {
			if err := c.withdraw(ctx, j, &record); err != nil {
				return err
			}
			approval, err = c.admissionBefore(ctx, plan, predecessor)
			if err != nil {
				return err
			}
		}
		// Reserve replaces the journal row. Keep the locked predecessor
		// separately for the fresh inventory read before Prepare.
		next := Record{Plan: plan, PlanSHA256: digest, Status: Applying}
		if err := c.install(ctx, j, &next, approval, predecessor); err != nil {
			return err
		}
		result = next.result()
		return nil
	})
	if err != nil {
		return Result{}, fmt.Errorf("apply native GRE: %w", err)
	}
	return result, nil
}

// Revoke removes exactly the recorded revision. A stale revocation cannot
// change a newer attempt. It may be called after expiry or loss of approval.
func (c *Coordinator) Revoke(ctx context.Context, linkID uuid.UUID, revision string) error {
	if linkID == uuid.Nil || revisionNumber(revision) == 0 {
		return wire.ErrNativeGREInvalid
	}
	err := c.store.WithLink(ctx, linkID, func(j Journal) error {
		record, found, err := j.Load(ctx)
		if err != nil {
			return fmt.Errorf("load native GRE for revoke: %w", err)
		}
		if !found || record.Plan.Revision != revision {
			return ErrStaleRevision
		}
		return c.withdraw(ctx, j, &record)
	})
	if err != nil {
		return fmt.Errorf("revoke native GRE: %w", err)
	}
	return nil
}

func revisionNumber(value string) uint64 {
	n, err := strconv.ParseUint(value, 10, 63)
	if err != nil || strconv.FormatUint(n, 10) != value {
		return 0
	}
	return n
}

func (r Record) result() Result {
	return Result{LinkID: r.Plan.LinkID, AttemptID: r.Plan.AttemptID, Revision: r.Plan.Revision, PlanSHA256: r.PlanSHA256, ValidUntil: r.Plan.ValidUntil}
}

func (r Record) fence(side Side) Fence {
	end := r.Plan.Entry
	if side == Exit {
		end = r.Plan.Exit
	}
	return Fence{
		Side: side, LinkID: r.Plan.LinkID, AttemptID: r.Plan.AttemptID,
		NodeID: end.NodeID, Generation: end.Generation, Revision: r.Plan.Revision,
		PlanSHA256: r.PlanSHA256, ValidUntil: r.Plan.ValidUntil,
	}
}

func checkReceipt(expected, actual Fence, err error) error {
	if err != nil {
		return fmt.Errorf("%s agent: %w", expected.Side, err)
	}
	if !actual.ValidUntil.Equal(expected.ValidUntil) {
		return ErrReceipt
	}
	actual.ValidUntil = expected.ValidUntil
	if actual != expected {
		return ErrReceipt
	}
	return nil
}

// Recover closes ambiguous or expired attempts using the current locked
// journal record. A recovery item queued for a previous revision is harmless.
func (c *Coordinator) Recover(ctx context.Context, linkID uuid.UUID) error {
	if linkID == uuid.Nil {
		return wire.ErrNativeGREInvalid
	}
	err := c.store.WithLink(ctx, linkID, func(j Journal) error {
		return recoverJournal(ctx, j, linkID, c.now, c.transport)
	})
	if err != nil {
		return fmt.Errorf("recover native GRE link: %w", err)
	}
	return nil
}
