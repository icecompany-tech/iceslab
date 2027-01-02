package nativegre

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

type Endpoint struct {
	Namespace  uint64
	NodeID     uuid.UUID
	Generation uuid.UUID
}

// NetlinkBackend must pin the namespace across operations. PrepareOwned
// atomically revalidates the observation token before changes and rejects
// foreign objects even if names or values match. CheckOwned checks the
// complete projection and live path. RemoveOwned is idempotent, including
// after partial writes, and never removes a differently owned object.
type NetlinkBackend interface {
	Observe(context.Context, Owner, NativeGREPlan) (Observation, error)
	PrepareOwned(context.Context, NetlinkPlan, string) error
	CheckOwned(context.Context, NetlinkPlan) error
	RemoveOwned(context.Context, Owner) error
}

// FenceBackend must install the scoped deny before any route is created.
// OpenProbed atomically verifies ownership and the exact closed projection,
// then arms an independent kernel timeout bounded by ValidUntil at commit.
// The default deny covers existing flows and precedes general allow rules.
// CloseOwned removes only the exact owner's permit, is safe with no permit,
// and leaves the scoped deny in place, including for former selectors.
type FenceBackend interface {
	FenceClosed(context.Context, FencePlan) error
	CheckProbeFence(context.Context, Drawing) (ProbeWitness, error)
	OpenProbed(context.Context, FencePlan, ProbeWitness) error
	CheckOpen(context.Context, FencePlan) error
	CloseOwned(context.Context, Owner) error
}

type Phase uint8

const (
	Preparing Phase = iota + 1
	Prepared
	Opening
	Active
	Closing
	Closed
)

type Record struct {
	// Intent identifies the empty scope before the first route write.
	// Only the separate ACK confirms complete installation and readback.
	RouteIntent string `json:",omitempty"`
	RouteACK    string `json:",omitempty"`
	// Canonical local intent for exact cleanup, not evidence of a write.
	// Legacy rows and closed tombstones have no projection.
	Projection string `json:",omitempty"`
	Owner      Owner
	Phase      Phase
	ValidUntil time.Time
	ProbeSHA   [32]byte
	ProbeFence ProbeWitness `json:",omitzero"`
}

// Journal serializes each slot across executor instances and generations.
// Lock is held until unlock or process death. Load returns a zero Record
// only for an absent slot. Store is atomic and durable. The closed revision
// must survive agent restart. Implementations must fail on unreadable state.
type Journal interface {
	Lock(context.Context, Slot) (unlock func(), err error)
	Load(context.Context, Slot) (Record, error)
	Store(context.Context, Slot, Record) error
}

// PairedProof is internal input from the authenticated coordinator and
// independent agent inventory.
type PairedProof struct {
	Entry, Exit       NativeGREAgent
	EntryACK, ExitACK NativeGREACK
}

type Executor struct {
	probing     sync.Map // Slot -> struct{}, one local probe per slot
	inventoryMu sync.Mutex
	inventory   interface {
		Snapshot(context.Context) (NativeGREInventory, error)
	}
	local   Endpoint
	netlink NetlinkBackend
	fence   FenceBackend
	journal Journal
	now     func() time.Time
	after   func(time.Duration, func())
}

func NewExecutor(local Endpoint, netlink NetlinkBackend, fence FenceBackend, journal Journal) (*Executor, error) {
	if local.Namespace == 0 || local.NodeID == uuid.Nil || local.Generation == uuid.Nil ||
		netlink == nil || fence == nil || journal == nil {
		return nil, ErrNativeGREInvalid
	}
	return &Executor{local: local, netlink: netlink, fence: fence, journal: journal, now: time.Now,
		after: func(delay time.Duration, callback func()) { time.AfterFunc(delay, callback) }}, nil
}

func (e *Executor) identify(plan NativeGREPlan) (Owner, Side, error) {
	if e.local.NodeID == plan.Entry.NodeID && e.local.NodeID == plan.Exit.NodeID ||
		len(plan.Policies) == 0 || len(plan.Policies) > nativeGREMaxPolicies ||
		plan.LinkID == uuid.Nil || plan.AttemptID == uuid.Nil {
		return Owner{}, 0, ErrNativeGREInvalid
	}
	owner, side, _, _, err := drawingIdentity(plan, Observation{
		Namespace: e.local.Namespace, Generation: e.local.Generation,
		Claims: NativeGRELocalResources{NodeID: e.local.NodeID},
	})
	return owner, side, err
}

func (e *Executor) draw(ctx context.Context, owner Owner, plan NativeGREPlan, pair NativeGREPair, peer NativeGRELocalResources) (Drawing, Observation, error) {
	observed, err := e.netlink.Observe(ctx, owner, plan)
	if err != nil {
		return Drawing{}, Observation{}, err
	}
	drawing, err := Compile(plan, pair, observed, peer, e.now())
	if err == nil && drawing.Netlink.Owner != owner {
		err = ErrNativeGREInvalid
	}
	return drawing, observed, err
}

func (e *Executor) load(ctx context.Context, slot Slot) (Record, error) {
	r, err := e.journal.Load(ctx, slot)
	if err == nil && r != (Record{}) && !validRecord(slot, r) {
		err = fmt.Errorf("%w: invalid lifecycle record", ErrNativeGREConflict)
	}
	return r, err
}

func validRecord(slot Slot, record Record) bool {
	return validOwner(slot, record.Owner) && !record.ValidUntil.IsZero() && record.Phase >= Preparing && record.Phase <= Closed
}

func validOwner(slot Slot, owner Owner) bool {
	return owner.Slot == slot && owner.LinkID != uuid.Nil && (owner.Side == EntrySide || owner.Side == ExitSide) &&
		owner.Generation != uuid.Nil && owner.AttemptID != uuid.Nil && owner.Revision > 0 && owner.Revision < 1<<63 &&
		owner.Digest != [32]byte{}
}

func (e *Executor) preparePlan(ctx context.Context, plan NativeGREPlan, pair NativeGREPair, peer NativeGRELocalResources) (Owner, error) {
	owner, _, err := e.identify(plan)
	if err != nil {
		return Owner{}, err
	}
	unlock, err := e.journal.Lock(ctx, owner.Slot)
	if err != nil {
		return Owner{}, err
	}
	defer unlock()
	current, err := e.load(ctx, owner.Slot)
	if err != nil {
		return Owner{}, err
	}
	switch {
	case current.Owner == owner && (current.Phase == Prepared || current.Phase == Active):
		drawing, _, err := e.draw(ctx, owner, plan, pair, peer)
		if err != nil {
			return Owner{}, err
		}
		if err := e.checkRecorded(ctx, current, drawing.Netlink); err != nil {
			return Owner{}, err
		}
		return owner, nil
	case current.Owner == owner && current.Phase != Closed:
		return Owner{}, errors.Join(ErrNativeGREConflict, e.rollback(ctx, current))
	case current.Owner.Revision >= owner.Revision || current.Phase != 0 && current.Phase != Closed:
		return Owner{}, ErrNativeGREConflict
	}
	drawing, observed, err := e.draw(ctx, owner, plan, pair, peer)
	if err != nil {
		return Owner{}, err
	}
	raw, err := encodeProjection(drawing.Netlink)
	if err != nil {
		return Owner{}, err
	}
	record := Record{Owner: owner, Phase: Preparing, ValidUntil: plan.ValidUntil, Projection: raw}
	if err := e.journal.Store(ctx, owner.Slot, record); err != nil {
		return Owner{}, err
	}
	if err := e.prepare(ctx, drawing, observed.Token, &record); err != nil {
		return Owner{}, errors.Join(err, e.rollback(ctx, record))
	}
	e.after(record.ValidUntil.Sub(e.now()), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		// Cleanup is best effort. The kernel permit has its own deadline.
		_ = e.Expire(ctx, owner)
	})
	return owner, nil
}

func (e *Executor) prepare(ctx context.Context, drawing Drawing, token string, record *Record) error {
	if err := e.fence.FenceClosed(ctx, drawing.Fence); err != nil {
		return err
	}
	if err := e.prepareRoutes(ctx, drawing.Netlink, token, record); err != nil {
		return err
	}
	if err := e.checkRecorded(ctx, *record, drawing.Netlink); err != nil {
		return err
	}
	if !e.now().Before(record.ValidUntil) {
		return ErrNativeGREUnready
	}
	prepared := *record
	if backend, ok := e.netlink.(receiptBackend); ok {
		receipt, err := backend.RouteReceipt(drawing.Netlink)
		if err != nil {
			return err
		}
		if receipt == "" || len(receipt) > 2048 || record.RouteIntent != "" && record.RouteIntent != receipt {
			return ErrNativeGREConflict
		}
		prepared.RouteACK = receipt
	}
	prepared.Phase = Prepared
	return e.journal.Store(ctx, record.Owner.Slot, prepared)
}

func (e *Executor) activatePlan(ctx context.Context, plan NativeGREPlan, pair NativeGREPair, peer NativeGRELocalResources, proof PairedProof, localProbe [32]byte) error {
	owner, _, err := e.identify(plan)
	if err != nil {
		return err
	}
	unlock, err := e.journal.Lock(ctx, owner.Slot)
	if err != nil {
		return err
	}
	defer unlock()
	record, err := e.load(ctx, owner.Slot)
	if err != nil {
		return err
	}
	if record.Owner != owner || record.Phase != Prepared && record.Phase != Active {
		return ErrNativeGREConflict
	}
	if localProbe == [32]byte{} || record.ProbeSHA != localProbe || !record.ProbeFence.valid() {
		return ErrNativeGREUnready
	}
	drawing, observed, err := e.draw(ctx, owner, plan, pair, peer)
	if err != nil {
		return err
	}
	if err := plan.Ready(pair, []NativeGRELocalResources{observed.Claims, peer},
		proof.Entry, proof.Exit, proof.EntryACK, proof.ExitACK, e.now()); err != nil {
		return err
	}
	if err := e.checkRecorded(ctx, record, drawing.Netlink); err != nil {
		return err
	}
	if !e.now().Before(record.ValidUntil) {
		return ErrNativeGREUnready
	}
	if record.Phase == Active {
		if err := e.fence.CheckOpen(ctx, drawing.Fence); err != nil {
			return errors.Join(err, e.rollback(ctx, record))
		}
		return nil
	}
	w, err := e.checkedProbeFence(ctx, drawing)
	if err != nil {
		return err
	}
	if w != record.ProbeFence {
		return ErrNativeGREConflict
	}
	record.Phase = Opening
	if err := e.journal.Store(ctx, owner.Slot, record); err != nil {
		return errors.Join(err, e.rollback(ctx, record))
	}
	if err := e.fence.OpenProbed(ctx, drawing.Fence, record.ProbeFence); err != nil {
		return errors.Join(err, e.rollback(ctx, record))
	}
	record.Phase = Active
	if err := e.journal.Store(ctx, owner.Slot, record); err != nil {
		return errors.Join(err, e.rollback(ctx, record))
	}
	if err := e.fence.CheckOpen(ctx, drawing.Fence); err != nil {
		return errors.Join(err, e.rollback(ctx, record))
	}
	if !e.now().Before(record.ValidUntil) {
		return errors.Join(ErrNativeGREUnready, e.rollback(ctx, record))
	}
	return nil
}

// Expire is suitable for a callback carrying the original owner. A missing
// callback or dead agent cannot keep the kernel permit alive.
func (e *Executor) Expire(ctx context.Context, owner Owner) error {
	return e.close(ctx, owner.Slot, &owner, true)
}

// Recover closes the durable owner, including one from a prior generation.
// It is called by the lifecycle owner before accepting commands for the slot.
func (e *Executor) Recover(ctx context.Context, slot Slot) error {
	return e.close(ctx, slot, nil, false)
}

func (e *Executor) close(ctx context.Context, slot Slot, exact *Owner, expiredOnly bool) error {
	if slot.Namespace != e.local.Namespace || slot.NodeID != e.local.NodeID || slot.LinkID == uuid.Nil {
		return ErrNativeGREInvalid
	}
	unlock, err := e.journal.Lock(ctx, slot)
	if err != nil {
		return err
	}
	defer unlock()
	record, err := e.load(ctx, slot)
	if err != nil {
		return err
	}
	if record.Phase == 0 || record.Phase == Closed || exact != nil && record.Owner != *exact ||
		expiredOnly && e.now().Before(record.ValidUntil) {
		return nil
	}
	return e.rollback(ctx, record)
}

func (e *Executor) rollback(ctx context.Context, record Record) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	owner := record.Owner
	record.Phase = Closing
	record.ProbeSHA = [32]byte{}
	record.ProbeFence = ProbeWitness{}
	journalErr := e.journal.Store(cleanup, owner.Slot, record)
	if err := e.fence.CloseOwned(cleanup, owner); err != nil {
		return errors.Join(journalErr, err)
	}
	if err := e.removeRecorded(cleanup, record); err != nil {
		return errors.Join(journalErr, err)
	}
	record.Phase, record.Projection, record.RouteACK, record.RouteIntent = Closed, "", "", ""
	return errors.Join(journalErr, e.journal.Store(cleanup, owner.Slot, record))
}
