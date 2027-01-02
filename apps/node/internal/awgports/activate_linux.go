package awgports

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// Only the live socket holder may enter this path. Neither a persisted
// anchor nor a successful permit read grants authority to install or retry.
type dnatInstaller struct{ authority *ReceiptSource }

type installedClaim struct {
	installation uuid.UUID
	digest       [32]byte
	row          dnatIntent
	holder       *PortClaim
}

// Retain the same socket owner across value copies and a lost activation
// result. Expiry or confirmed closure wakes the waiter exactly once.
func (s *ReceiptSource) retainClaim(id uuid.UUID, digest [32]byte, row dnatIntent, c *PortClaim) error {
	live := &installedClaim{id, digest, row, c}
	if _, loaded := s.claims.LoadOrStore(row.Instance, live); loaded {
		return ErrPortCheckUncertain
	}
	go func() { <-c.Done(); s.claims.CompareAndDelete(row.Instance, live) }()
	return nil
}

func submissionChain(id uuid.UUID) string { return fmt.Sprintf("pending_%x", id[:]) }

// The kernel records submission without installing any permit. The empty,
// unhooked chain is consumed once, by either activation or withdrawal.
func submissionPacket(gen uint32, row dnatIntent, now time.Time) (*dnatPacket, error) {
	if gen >= ^uint32(0)-2 {
		return nil, ErrInvalidPortCheck
	}
	if _, e := activationLifetime(gen, row, now); e != nil {
		return nil, e
	}
	p := &dnatPacket{pending: make(map[uint32]int)}
	p.message(16, 0, nftAttr(nil, 1, binary.BigEndian.AppendUint32(nil, gen)))
	table := nftAttr(nil, 1, []byte(dnatTable(row.Proof)+"\x00"))
	p.message(0xa03, syscall.NLM_F_CREATE|syscall.NLM_F_EXCL|syscall.NLM_F_ACK, nftAttr(table, 3, []byte(submissionChain(row.Instance)+"\x00")))
	p.message(17, 0, nil)
	return p, nil
}

func activationLifetime(gen uint32, row dnatIntent, now time.Time) (int64, error) {
	if gen == 0 || gen >= ^uint32(0)-1 || row.Proof.Reservation.Ref.Version != 2 {
		return 0, ErrInvalidPortCheck
	}
	expected, err := newDNATIntent(row.Proof, row.Instance, dnatState{Identity: row.Kernel}, now)
	if err != nil || expected != row {
		return 0, ErrPortCheckUncertain
	}
	left := row.Proof.RouteUntil.Truncate(time.Second).Sub(now).Milliseconds()
	if left <= 0 {
		return 0, ErrPortCheckUncertain
	}
	return left, nil
}

func activationPacket(gen uint32, row dnatIntent, now time.Time) (*dnatPacket, error) {
	left, err := activationLifetime(gen, row, now)
	if err != nil {
		return nil, err
	}
	p := &dnatPacket{pending: make(map[uint32]int)}
	p.message(16, 0, nftAttr(nil, 1, binary.BigEndian.AppendUint32(nil, gen)))
	table := nftAttr(nil, 1, []byte(dnatTable(row.Proof)+"\x00"))
	p.message(0xa05, syscall.NLM_F_ACK, nftAttr(table, 3, []byte(submissionChain(row.Instance)+"\x00")))
	// The exclusive marker survives CLOSE, timeout and DRAIN. The marker
	// and the single timed element must succeed or fail as one transaction.
	const flags = syscall.NLM_F_CREATE | syscall.NLM_F_EXCL | syscall.NLM_F_ACK
	p.message(0xa03, flags, nftAttr(table, 3, []byte("activated\x00")))
	key := nftAttr(nil, 1, binary.NativeEndian.AppendUint32(nil, uint32(row.Proof.Uplink)))
	item := nftAttr(nil, 0x8001, key)
	item = nftAttr(item, 4, binary.BigEndian.AppendUint64(nil, uint64(left)))
	set := nftAttr(table, 2, []byte(permitSet(row.Instance)+"\x00"))
	p.message(0xa0c, flags, nftAttr(set, 0x8003, nftAttr(nil, 0x8001, item)))
	p.message(17, 0, nil)
	return p, nil
}

func sameDNATDirectory(log *dnatLog, path string) bool {
	a, e := log.Stat()
	b, f := os.Lstat(path)
	return e == nil && f == nil && b.IsDir() && os.SameFile(a, b) && ownedDNAT(log.File, syscall.S_IFDIR|0700)
}

type pendingPort struct {
	scope                      dnatScope
	digest                     [32]byte
	gen                        uint32
	row                        dnatIntent
	claim                      *PortClaim
	controller, agent          os.FileInfo
	command, arm, confirmation InstallCommand
	armDeadline                time.Time
}

func (w dnatInstaller) prepare(ctx context.Context, l *dnatLog, scope dnatScope, claim *PortClaim, pin func(dnatAnchor) error, out *pendingPort) error {
	s := w.authority
	if s == nil || l == nil || l.File == nil || claim == nil || claim.release == nil || pin == nil ||
		!scope.valid() || len(scope.Reservations) != 1 || scope.Reservations[0].Version != 2 ||
		scope.Reservations[0] != claim.proof.Reservation.Ref || scope.Node != s.node || scope.Generation != s.generation ||
		scope.Namespace != s.ns || scope.Boot != s.boot || claim.proof.NodeID != s.node || claim.proof.Generation != s.generation {
		return ErrInvalidPortCheck
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	agentDir := filepath.Join(s.root, "agent", scope.Installation.String())
	current := func() bool { return s.current() && sameDNATDirectory(l, agentDir) }
	if !current() {
		return ErrPortCheckUncertain
	}
	bin, _, err := receiptNFT(s.digest, s.nft)
	if err != nil {
		return err
	}
	defer bin.Close()
	inspect := func(ctx context.Context, p ExitObservation, id uuid.UUID) (dnatState, error) {
		data, err := listReceiptTable(ctx, bin, dnatTable(p))
		if err != nil {
			return dnatState{}, err
		}
		return parseDNATState(data, p, id, true)
	}
	prepare := func(ctx context.Context, plan string) error {
		if !current() {
			return ErrPortCheckUncertain
		}
		cmd := receiptCommand(ctx, bin, "-f", "-")
		cmd.Stdin = strings.NewReader(plan)
		if cmd.Run() != nil {
			return ErrPortCheckUncertain
		}
		return nil
	}
	digest, gen, rows, err := l.prepareGrants(ctx, []*PortClaim{claim}, inspect, readDNATGeneration, prepare, scope.Installation, func(a dnatAnchor) error {
		if ctx.Err() != nil || !scope.matches(a.Scope) || !current() {
			return ErrPortCheckUncertain
		}
		return pin(a)
	})
	if err != nil {
		return err
	}

	if !current() || s.retainClaim(scope.Installation, digest, rows[0], claim) != nil {
		return ErrPortCheckUncertain
	}
	*out = pendingPort{scope: scope, digest: digest, gen: gen, row: rows[0], claim: claim}
	return nil
}

type installationStep uint8

const (
	stagePort installationStep = iota + 1
	confirmPort
	openPort
)

func (a *pendingPort) activate(ctx context.Context, s *ReceiptSource, l, ctrl *dnatLog, step installationStep) error {
	if step != stagePort && step != confirmPort && step != openPort {
		return ErrInvalidPortCheck
	}
	scope := a.scope
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	agentDir := filepath.Join(s.root, "agent", scope.Installation.String())
	ctrlDir := filepath.Join(s.root, "controller", scope.Installation.String())
	current := func() bool { return s.current() && sameDNATDirectory(l, agentDir) }
	if !current() {
		return ErrPortCheckUncertain
	}
	bin, _, err := receiptNFT(s.digest, s.nft)
	if err != nil {
		return err
	}
	defer bin.Close()
	inspect := func(ctx context.Context, p ExitObservation, id uuid.UUID) (dnatState, error) {
		data, err := listReceiptTable(ctx, bin, dnatTable(p))
		if err != nil {
			return dnatState{}, err
		}
		return parseDNATState(data, p, id, true)
	}

	row, gen, digest, claim := a.row, a.gen, a.digest, a.claim
	pinned := func() bool {
		sum, e := ctrl.lookup(scope)
		saved, f := l.load(dnatAnchor{Scope: scope, Intent: digest})
		return e == nil && sum == digest && f == nil && len(saved) == 1 && saved[0] == row && sameDNATDirectory(ctrl, ctrlDir) && current()
	}
	if !pinned() {
		return ErrPortCheckUncertain
	}
	if step == stagePort {
		// Verify the same live grant on both sides of the blocking journal
		// read. An earlier affirmative observation cannot authorize a delayed
		// submission. Neither a failed lookup nor the packet is retried.
		err = sendDNATPacket(ctx, func() (*dnatPacket, error) {
			proof, e := claim.Check(ctx)
			if e != nil || proof != row.Proof || claim.instance != row.Instance || !pinned() {
				return nil, ErrPortCheckUncertain
			}
			proof, e = claim.Check(ctx)
			if e != nil || proof != row.Proof || claim.instance != row.Instance ||
				!claim.state.CompareAndSwap(claimStaged, claimSubmitted) || claim.lifetime.Err() != nil {
				return nil, ErrPortCheckUncertain
			}
			if !a.armLive(time.Now()) {
				return nil, ErrPortCheckUncertain
			}
			packet, e := submissionPacket(gen, row, time.Now())
			if e != nil || claim.state.Load() != claimSubmitted || claim.lifetime.Err() != nil || checkClaimScope(ctx, row.Proof) != nil {
				return nil, ErrPortCheckUncertain
			}
			return packet, nil
		})
		if err != nil {
			return a.finishActivation(ctx, claim, row, gen, inspect, pinned, err)
		}
	} else {
		// COMMIT must return a closed ACK. OPEN is the panel's separate
		// one-shot authorization after its transaction has committed.
		proof, e := claim.check(ctx, step == openPort)
		if e != nil || proof != row.Proof || claim.instance != row.Instance || claim.state.Load() != claimSubmitted || claim.local == nil {
			return a.finishActivation(ctx, claim, row, gen+1, inspect, pinned, ErrPortCheckUncertain)
		}
	}
	pending, e := inspect(ctx, row.Proof, row.Instance)
	after, f := readDNATGeneration(ctx)
	if e != nil || f != nil || after != gen+1 || pending != (dnatState{Identity: row.Kernel, Pending: true}) || !pinned() {
		return a.finishActivation(ctx, claim, row, gen, inspect, pinned, ErrPortCheckUncertain)
	}

	if step == stagePort {
		// Verify both sides of the final closed readback. No grant is
		// installed by ARM, even on success or loss of its reply.
		proof, err := claim.Check(ctx)
		if err == nil && proof == row.Proof && claim.instance == row.Instance && pinned() {
			actual, e := inspect(ctx, row.Proof, row.Instance)
			g, f := readDNATGeneration(ctx)
			if e == nil && f == nil && actual == pending && g == after {
				proof, err = claim.Check(ctx)
				if err == nil && proof == row.Proof && claim.state.Load() == claimSubmitted {
					return nil
				}
			}
		}
		return a.finishActivation(ctx, claim, row, after, inspect, pinned, ErrPortCheckUncertain)
	}
	if step == confirmPort {
		proof, e := claim.Check(ctx)
		if e != nil || proof != row.Proof || claim.instance != row.Instance || claim.state.Load() != claimSubmitted || claim.lifetime.Err() != nil || ctx.Err() != nil {
			return a.finishActivation(ctx, claim, row, after, inspect, pinned, ErrPortCheckUncertain)
		}
		return nil
	}
	// The two closed phases ran under earlier transactions. An OPEN may
	// already have been dispatched when its own writer disconnects. Require
	// fresh authority while still closed, then only local reads through send
	// and readback. Never retry an ambiguous submission.
	err = sendDNATPacket(ctx, func() (*dnatPacket, error) {
		proof, e := claim.Check(ctx)
		if e != nil || proof != row.Proof || claim.instance != row.Instance || !pinned() {
			return nil, ErrPortCheckUncertain
		}
		proof, e = claim.check(ctx, true)
		if e != nil || proof != row.Proof || claim.instance != row.Instance ||
			claim.state.Load() != claimSubmitted || claim.lifetime.Err() != nil || checkClaimScope(ctx, row.Proof) != nil {
			return nil, ErrPortCheckUncertain
		}
		now := time.Now()
		if !a.armLive(now) {
			return nil, ErrPortCheckUncertain
		}
		return activationPacket(after, row, now)
	})
	return a.finishActivation(ctx, claim, row, after, inspect, pinned, err)
}

// Absence of a positive result after submission never authorizes a retry.
// Attempt a bounded close only if the exact immutable installation is still
// owned. Retain the socket guard even if closing or its readback fails.
func (a *pendingPort) finishActivation(ctx context.Context, claim *PortClaim, row dnatIntent, gen uint32, inspect inspectDNAT, pinned func() bool, sendErr error) error {
	if sendErr == nil {
		// Check the actual local exit again. This cannot authorize a grant.
		proof, e := claim.check(ctx, true)
		if e != nil || proof != row.Proof || claim.instance != row.Instance {
			sendErr = ErrPortCheckUncertain
		}
	}
	if sendErr == nil {
		active, e := inspect(ctx, row.Proof, row.Instance)
		after, f := readDNATGeneration(ctx)
		if e == nil && active == (dnatState{Identity: row.Kernel, Activated: true, Permitted: true}) &&
			f == nil && after == gen+1 && pinned() && claim.state.Load() == claimSubmitted && claim.lifetime.Err() == nil && checkClaimScope(ctx, row.Proof) == nil && a.armLive(time.Now()) {
			return nil
		}
	}
	claim.retire()
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	before, e := readDNATGeneration(stop)
	if e != nil || (before != gen && before != gen+1) || !pinned() {
		return ErrPortCheckUncertain
	}
	actual, e := inspect(stop, row.Proof, row.Instance)
	if e != nil || actual.Identity != row.Kernel || actual.Withdrawn || !pinned() {
		return ErrPortCheckUncertain
	}
	if applyDNATChange(stop, before, dnatChange{rows: []dnatIntent{row}, cancelPending: actual.Pending}) != nil {
		return ErrPortCheckUncertain
	}
	closed, e := inspect(stop, row.Proof, row.Instance)
	if e != nil || closed != (dnatState{Identity: row.Kernel, Activated: true, Withdrawn: true}) || !pinned() {
		return ErrPortCheckUncertain
	}
	if sendErr != nil {
		return sendErr
	}
	return ErrPortCheckUncertain
}
