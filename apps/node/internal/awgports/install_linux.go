package awgports

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/google/uuid"
)

// PreparedIntent is a read-only recovery hint for a panel that lost
// PREPARE. A live or modified table cannot authenticate a missing pin.
func (s *ReceiptSource) PreparedIntent(ctx context.Context, installation, reservation, generation uuid.UUID, scope [32]byte) ([32]byte, error) {
	var digest [32]byte
	if s == nil || generation != s.generation || scope == digest {
		return digest, ErrInvalidPortCheck
	}
	err := s.withInstallation(ctx, installation, reservation, func(t CleanupTarget, list receiptList) error {
		if len(t.Reservations) != 1 || t.Reservations[0] != (ReservationRef{ID: reservation, Version: 2}) {
			return ErrPortCheckUncertain
		}
		l, e := lockDNAT(t.Directory)
		if e != nil {
			return e
		}
		defer l.Close()
		anchor := dnatAnchor{Scope: dnatScope{Installation: installation, Node: t.Node, Generation: generation, Boot: t.Boot, Namespace: t.Namespace, Reservations: t.Reservations}, Intent: t.Intent}
		rows, e := l.load(anchor)
		if e != nil || len(rows) != 1 || rows[0].Proof.mappingDigest() != scope {
			return ErrPortCheckUncertain
		}
		row := rows[0]
		before, e := readDNATGeneration(ctx)
		if e != nil || before == 0 {
			return ErrPortCheckUncertain
		}
		data, e := list(ctx, dnatTable(row.Proof))
		if e != nil {
			return e
		}
		actual, e := parseDNATState(data, row.Proof, row.Instance, false)
		after, f := readDNATGeneration(ctx)
		if e != nil || f != nil || before != after || actual != (dnatState{Identity: row.Kernel}) {
			return ErrPortCheckUncertain
		}
		digest = t.Intent
		return nil
	})
	if err != nil {
		return [32]byte{}, err
	}
	return digest, nil
}

// InstallSource requires a trusted local issuer. The caller must resolve an
// independent reservation and live route on every PortClaim.Check. A remote
// command alone cannot establish an exit interface or proof of GRE ownership.
type InstallSource struct {
	Authority *ReceiptSource
	Claim     func(context.Context, InstallCommand) (*PortClaim, error)
	pending   sync.Map
}

func (w *InstallSource) Install(ctx context.Context, q InstallCommand) ([32]byte, error) {
	received := time.Now()
	var zero [32]byte
	if w == nil || w.Authority == nil || w.Claim == nil || !q.Valid(q.Intent != "") || ctx.Err() != nil {
		return zero, ErrInvalidPortCheck
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	s := w.Authority
	if q.Node != s.node || q.Generation != s.generation || !s.current() {
		return zero, ErrPortCheckUncertain
	}
	release, e := s.acquire(ctx, q.Installation)
	if e != nil {
		return zero, e
	}
	defer release()
	ctrlDir := filepath.Join(s.root, "controller", q.Installation.String())
	agentDir := filepath.Join(s.root, "agent", q.Installation.String())
	if q.Intent == "" {
		return w.prepare(ctx, q, ctrlDir, agentDir)
	}
	val, ok := w.pending.Load(q.Installation)
	if !ok {
		return zero, ErrPortCheckUncertain
	}
	a := val.(*pendingPort)
	step := stagePort
	if q.OpenOf != uuid.Nil {
		step = openPort
	} else if q.CommitOf != uuid.Nil {
		step = confirmPort
	}
	if !a.accepts(q) {
		return zero, ErrPortCheckUncertain
	}
	deadline := a.submissionDeadline(q, received)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if ctx.Err() != nil || time.Now().UnixMilli() >= q.ArmBeforeMS || !w.pending.CompareAndDelete(q.Installation, a) {
		return zero, ErrPortCheckUncertain
	}
	if step == stagePort {
		a.arm, a.armDeadline = q, deadline
	}
	// Never reconstruct this capability from disk, including after a restart.
	ctrl, e := lockDNAT(ctrlDir)
	if e != nil {
		return zero, e
	}
	defer ctrl.Close()
	l, e := lockDNAT(agentDir)
	if e != nil {
		return zero, e
	}
	defer l.Close()
	c, ce := ctrl.Stat()
	j, je := l.Stat()
	if ce != nil || je != nil || !os.SameFile(c, a.controller) || !os.SameFile(j, a.agent) {
		return zero, ErrPortCheckUncertain
	}
	if e = a.activate(ctx, s, l, ctrl, step); e != nil {
		return zero, e
	}
	if step != openPort {
		// Only the original in-memory socket holder may consume the staged
		// command. A restart loses this capability and leaves cleanup only.
		if step == confirmPort {
			a.confirmation = q
		}
		if _, loaded := w.pending.LoadOrStore(q.Installation, a); loaded {
			return zero, ErrPortCheckUncertain
		}
		if a.claim.lifetime.Err() != nil || a.claim.state.Load() != claimSubmitted || ctx.Err() != nil {
			w.pending.CompareAndDelete(q.Installation, a)
			return zero, ErrPortCheckUncertain
		}
	}
	return a.digest, nil
}

// Commit and open reuse the elapsed-time bound fixed when ARM arrived.
// Never derive a fresh duration from a later UTC reading for either one.
func (a *pendingPort) submissionDeadline(q InstallCommand, received time.Time) time.Time {
	if q.CommitOf != uuid.Nil || q.OpenOf != uuid.Nil {
		return a.armDeadline
	}
	return received.Add(min(time.Second, time.UnixMilli(q.ArmBeforeMS).Sub(received)))
}

func (a *pendingPort) armLive(now time.Time) bool {
	return now.Before(a.armDeadline) && now.UnixMilli() < a.arm.ArmBeforeMS
}

func (a *pendingPort) accepts(q InstallCommand) bool {
	if q.Nonce == uuid.Nil || q.Nonce == a.command.Nonce || q.Intent != fmt.Sprintf("%x", a.digest) {
		return false
	}
	if q.OpenOf != uuid.Nil {
		if q.OpenOf != a.confirmation.Nonce || q.Nonce == a.arm.Nonce || q.Nonce == a.confirmation.Nonce || a.confirmation.CommitOf != a.arm.Nonce || a.arm.Nonce == uuid.Nil {
			return false
		}
		q.OpenOf = uuid.Nil
		q.Nonce = a.confirmation.Nonce
		return q == a.confirmation
	}
	if a.confirmation != (InstallCommand{}) {
		return false
	}
	if q.CommitOf != uuid.Nil {
		if q.CommitOf != a.arm.Nonce || q.Nonce == a.arm.Nonce {
			return false
		}
		q.CommitOf = uuid.Nil
		q.Nonce = a.arm.Nonce
		return q == a.arm
	}
	q.Intent = ""
	q.ArmBeforeMS = 0
	q.Nonce = a.command.Nonce
	return a.arm == (InstallCommand{}) && q == a.command
}

func (w *InstallSource) prepare(ctx context.Context, q InstallCommand, ctrlDir, agentDir string) ([32]byte, error) {
	var zero [32]byte
	s := w.Authority
	// Preparation is cancellable, but the bound sockets must outlive its HTTP
	// response. The actual local claim also has its own absolute route cutoff.
	life, cancel := context.WithDeadline(context.WithoutCancel(ctx), time.Unix(q.Until, 0))
	stop := context.AfterFunc(ctx, cancel)
	bounded := time.AfterFunc(3*time.Second, cancel)
	keep := false
	defer func() {
		if !keep {
			stop()
			bounded.Stop()
			cancel()
		}
	}()
	c, e := w.Claim(life, q)
	if e != nil || c == nil {
		return zero, ErrPortCheckUncertain
	}
	defer func() {
		if !keep {
			_ = c.Close()
		}
	}()
	ref := ReservationRef{ID: q.Reservation, Version: 2}
	if c.local == nil || c.proof.Reservation.Ref != ref || c.proof.mappingDigest() != q.Mapping() || c.proof.NodeID != s.node || c.proof.Generation != s.generation ||
		c.proof.Namespace != s.ns || c.state.Load() != claimHeld || !s.current() || ctx.Err() != nil {
		return zero, ErrPortCheckUncertain
	}
	scope := dnatScope{Installation: q.Installation, Node: s.node, Generation: s.generation, Boot: s.boot, Namespace: s.ns, Reservations: []ReservationRef{ref}}
	// Both directories are create-only. Never adopt an abandoned preparation.
	if os.Mkdir(ctrlDir, 0700) != nil || os.Mkdir(agentDir, 0700) != nil {
		return zero, ErrPortCheckUncertain
	}
	ctrl, e := lockDNAT(ctrlDir)
	if e != nil {
		return zero, e
	}
	defer ctrl.Close()
	l, e := lockDNAT(agentDir)
	if e != nil {
		return zero, e
	}
	defer l.Close()
	var a pendingPort
	pin := func(anchor dnatAnchor) error {
		if !sameDNATDirectory(ctrl, ctrlDir) {
			return ErrPortCheckUncertain
		}
		return ctrl.pin(scope, anchor)
	}
	if e = (dnatInstaller{authority: s}).prepare(ctx, l, scope, c, pin, &a); e != nil {
		return zero, e
	}
	a.command = q
	a.controller, e = ctrl.Stat()
	if e != nil {
		return zero, ErrPortCheckUncertain
	}
	a.agent, e = l.Stat()
	if e != nil || !sameDNATDirectory(ctrl, ctrlDir) || !sameDNATDirectory(l, agentDir) || !stop() || !bounded.Stop() ||
		life.Err() != nil || ctx.Err() != nil {
		return zero, ErrPortCheckUncertain
	}
	if _, loaded := w.pending.LoadOrStore(q.Installation, &a); loaded {
		return zero, ErrPortCheckUncertain
	}
	keep = true
	go func() { <-c.Done(); w.pending.CompareAndDelete(q.Installation, &a); cancel() }()
	return a.digest, nil
}
