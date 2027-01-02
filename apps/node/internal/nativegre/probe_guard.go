package nativegre

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"
)

// ProbeWitness identifies the exact deny table and tunnel observed before
// and after a probe. It stays local and cannot be supplied by a coordinator.
type ProbeWitness struct {
	TableHandle    uint64
	InterfaceIndex int
}

func (w ProbeWitness) valid() bool {
	return w.TableHandle != 0 && w.InterfaceIndex > 0 && w.InterfaceIndex <= math.MaxInt32
}

func copyProbeDrawing(d Drawing) Drawing {
	d.Netlink.Rules = slices.Clone(d.Netlink.Rules)
	d.Netlink.Routes = slices.Clone(d.Netlink.Routes)
	d.Fence.Policies = slices.Clone(d.Fence.Policies)
	return d
}

func (e *Executor) checkedProbeFence(ctx context.Context, d Drawing) (ProbeWitness, error) {
	w, err := e.fence.CheckProbeFence(ctx, copyProbeDrawing(d))
	if err != nil {
		return ProbeWitness{}, err
	}
	if !w.valid() {
		return ProbeWitness{}, ErrNativeGREUnready
	}
	return w, ctx.Err()
}

func (c *Control) measureClosed(ctx context.Context, r Record, d Drawing) (NativeGREACK, ProbeWitness, error) {
	e := c.executor
	timeout, cancel := context.WithTimeout(ctx, r.ValidUntil.Sub(e.now()))
	defer cancel()
	if err := e.checkRecorded(timeout, r, d.Netlink); err != nil {
		return NativeGREACK{}, ProbeWitness{}, err
	}
	before, err := e.checkedProbeFence(timeout, d)
	if err != nil {
		return NativeGREACK{}, ProbeWitness{}, err
	}
	start := e.now()
	if !start.Before(r.ValidUntil) {
		return NativeGREACK{}, ProbeWitness{}, ErrNativeGREUnready
	}
	ack, err := c.probes.ProbeClosed(timeout, copyProbeDrawing(d))
	if err != nil {
		return NativeGREACK{}, ProbeWitness{}, err
	}
	ack.Egress = slices.Clone(ack.Egress)
	if ack.ObservedAt.Before(start) || ack.ObservedAt.After(e.now()) {
		return NativeGREACK{}, ProbeWitness{}, ErrNativeGREUnready
	}
	if err := e.checkRecorded(timeout, r, d.Netlink); err != nil {
		return NativeGREACK{}, ProbeWitness{}, err
	}
	after, err := e.checkedProbeFence(timeout, d)
	if err != nil {
		return NativeGREACK{}, ProbeWitness{}, err
	}
	if before != after {
		return NativeGREACK{}, ProbeWitness{}, ErrNativeGREConflict
	}
	return ack, before, nil
}

// Supersede a prepared proof durably before a potentially blocking inspection.
// Cancellation can stop the measurement but cannot preserve the old permit.
func (e *Executor) resetProbe(ctx context.Context, owner Owner, until time.Time) error {
	reset, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	unlock, err := e.journal.Lock(reset, owner.Slot)
	if err != nil {
		return err
	}
	defer unlock()
	record, err := e.load(reset, owner.Slot)
	if err != nil {
		return err
	}
	if record.Owner != owner || record.Phase != Prepared || !record.ValidUntil.Equal(until) {
		return ErrNativeGREConflict
	}
	if record.ProbeSHA == ([32]byte{}) && record.ProbeFence == (ProbeWitness{}) {
		return nil
	}
	record.ProbeSHA = [32]byte{}
	record.ProbeFence = ProbeWitness{}
	if err := e.journal.Store(reset, owner.Slot, record); err != nil {
		return errors.Join(err, e.rollback(reset, record))
	}
	return nil
}
