package awgports

import (
	"context"
	"errors"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const (
	claimHeld uint32 = iota
	claimStaged
	claimSubmitted
	claimRetired
	claimSealed
)

// PortClaim owns only local non-listening sockets, never a DNAT receipt.
// Keep the parent alive through withdrawal and Close after kernel confirmation.
// The kernel dataplane must enforce its own deadline even on process loss.
type PortClaim struct {
	// Distinguish successive socket holders, including a restart at the
	// same reservation revision. An old activation cannot target a new set.
	instance uuid.UUID
	// Shared across value copies, like the one-shot descriptor release.
	state    *atomic.Uint32
	proof    ExitObservation
	observe  ObserveExit
	local    ObserveExit
	lifetime context.Context
	done     <-chan struct{}
	release  func() error
}

// ClaimAWGPortWithLocalCheck separates the fresh issuer lookup used for
// authorization from the local readback used only to reject a changed
// route after submission. The latter must not wait for an issuer response.
func ClaimAWGPortWithLocalCheck(ctx context.Context, ref ReservationRef, observe ObserveExit,
	local func(context.Context, ExitObservation) (ExitObservation, error),
) (*PortClaim, error) {
	if local == nil {
		return nil, ErrInvalidPortCheck
	}
	claim, err := ClaimAWGPort(ctx, ref, observe)
	if err != nil {
		return nil, err
	}
	original := claim.proof
	claim.local = func(ctx context.Context, key ReservationRef) (ExitObservation, error) {
		if key != original.Reservation.Ref {
			return ExitObservation{}, ErrPortCheckUncertain
		}
		return local(ctx, original)
	}
	return claim, nil
}

// Charge all pending and live claims against a single descriptor budget.
// Leave at least three quarters of the soft limit for the rest of the node.
var portDescriptors atomic.Int64

func bindPortRange(ctx context.Context, q portQuery) ([]int, error) {
	n := int64(q.last) - int64(q.first) + 1
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return nil, ErrPortCheckUncertain
	}
	if uint64(portDescriptors.Add(n)) > limit.Cur/4 {
		portDescriptors.Add(-n)
		return nil, ErrPortCheckUncertain
	}
	sockets := make([]int, 0, n)
	complete := false
	defer func() {
		if !complete {
			_ = releasePorts(sockets)
			portDescriptors.Add(-(n - int64(len(sockets))))
		}
	}()
	kind := syscall.SOCK_DGRAM
	if q.protocol == syscall.IPPROTO_TCP {
		kind = syscall.SOCK_STREAM
	}
	for port := int(q.first); port <= int(q.last); port++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fd, err := syscall.Socket(syscall.AF_INET, kind|syscall.SOCK_CLOEXEC, int(q.protocol))
		if err != nil {
			return nil, ErrPortCheckUncertain
		}
		sockets = append(sockets, fd)
		// No REUSEADDR, REUSEPORT, FREEBIND, wildcard or listen. A successful
		// bind also excludes a TCP socket omitted from older INET_DIAG dumps.
		local := syscall.SockaddrInet4{Port: port, Addr: q.local.As4()}
		if err = syscall.Bind(fd, &local); err != nil {
			if errors.Is(err, syscall.EADDRINUSE) {
				return nil, ErrPortConflict
			}
			return nil, ErrPortCheckUncertain
		}
		address, err := syscall.Getsockname(fd)
		got, ok := address.(*syscall.SockaddrInet4)
		if err != nil || !ok || got.Addr != local.Addr || got.Port != port {
			return nil, ErrPortCheckUncertain
		}
	}
	complete = true
	return sockets, nil
}

func releasePorts(fds []int) error {
	var err error
	for _, fd := range fds {
		if syscall.Close(fd) != nil {
			err = ErrPortCheckUncertain
		}
	}
	portDescriptors.Add(-int64(len(fds)))
	return err
}

// ClaimAWGPort pins the entire address/transport/range between the same
// two authority observations as PrepareAWGPort. An incomplete diagnostic
// dump fails closed. Unlike a read-only check, a negative dump alone never
// suffices here: every exclusive bind must also succeed.
func ClaimAWGPort(ctx context.Context, ref ReservationRef, observe ObserveExit) (*PortClaim, error) {
	if observe == nil {
		return nil, ErrInvalidPortCheck
	}
	var proof ExitObservation
	var claim *PortClaim
	read := func(ctx context.Context, key ReservationRef) (ExitObservation, error) {
		if claim != nil {
			// The second observation can block. Release on the preparation
			// timeout even if the observer ignores its context.
			stop := context.AfterFunc(ctx, func() { _ = claim.Close() })
			defer stop()
		}
		var err error
		proof, err = observe(ctx, key)
		return proof, err
	}
	acquire := func(check context.Context, ns uint64, ip netip.Addr, proto string, first, last uint16) error {
		q, err := newPortQuery(ip, proto, first, last)
		if err != nil {
			return err
		}
		return inspectLocalPorts(check, ns, currentNetworkNamespace, func(scan context.Context) (bool, error) {
			conflict, err := dumpLocalPorts(scan, q)
			if conflict || err != nil {
				return conflict, err
			}
			instance, err := uuid.NewRandom()
			if err != nil {
				return false, ErrPortCheckUncertain
			}
			fds, err := bindPortRange(scan, q)
			if err != nil {
				return false, err
			}
			deadline := proof.RouteUntil.Truncate(time.Second)
			lifetime, cancel := context.WithCancel(ctx)
			// Request cancellation retires authorization. A staged grant
			// can still exist in the kernel, so socket ownership has a
			// separate hard stop at the route cutoff.
			hard, stop := context.WithDeadline(context.Background(), deadline)
			done := make(chan struct{})
			claim = &PortClaim{state: new(atomic.Uint32), instance: instance, proof: proof.normalized(), observe: observe, lifetime: lifetime, done: done}
			claim.release = sync.OnceValue(func() error {
				defer close(done)
				claim.state.Store(claimRetired)
				stop()
				cancel()
				return releasePorts(fds)
			})
			context.AfterFunc(hard, func() {
				if hard.Err() == context.DeadlineExceeded {
					claim.stopClaim()
					cancel()
					claim.expire(deadline)
				}
			})
			context.AfterFunc(lifetime, claim.retire)
			return false, nil
		})
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := prepareAWGPort(ctx, ref, read, acquire, time.Now)
	if err == nil {
		err = checkClaimScope(claim.lifetime, claim.proof)
	}
	if err != nil {
		if claim != nil {
			_ = claim.Close()
		}
		return nil, err
	}
	return claim, nil
}

func checkClaimScope(ctx context.Context, o ExitObservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ns, err := currentNetworkNamespace()
	if err != nil || ns != o.Namespace || !o.valid(o.Reservation.Ref, time.Now()) {
		return ErrPortCheckUncertain
	}
	return ctx.Err()
}

// The scheduled timer measures elapsed time. The route's absolute UTC
// cutoff can still be in the future if the wall clock moved backwards.
// Do not make the sockets reusable until both deadlines have passed.
// This wait only delays reuse; it does not renew any kernel permit.
func (c *PortClaim) expire(deadline time.Time) {
	for remaining := time.Until(deadline); remaining > 0; remaining = time.Until(deadline) {
		timer := time.NewTimer(remaining)
		select {
		case <-c.done:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	_ = c.release()
}

// The state and release function are shared by all value copies. Once
// submission wins, cancellation or Close can invalidate the result but
// must not free any bind while a kernel grant might still be effective.
func (c *PortClaim) stopClaim() uint32 {
	for {
		prior := c.state.Load()
		next := uint32(claimRetired)
		if prior == claimSealed || prior == claimSubmitted {
			next = claimSealed
		}
		if c.state.CompareAndSwap(prior, next) {
			return prior
		}
	}
}
func (c *PortClaim) retire() {
	if c.stopClaim() == claimHeld {
		_ = c.release()
	}
}

// Check revalidates the exact reservation and current route. Failure retires
// the claim. Once a disabled DNAT plan has escaped, an activation could be
// in flight. Retain the sockets until explicit cleanup or the hard deadline.
func (c *PortClaim) Check(ctx context.Context) (ExitObservation, error) {
	return c.check(ctx, false)
}

func (c *PortClaim) check(ctx context.Context, localOnly bool) (ExitObservation, error) {
	if c == nil || c.release == nil {
		return ExitObservation{}, ErrInvalidPortCheck
	}
	if c.state.Load() >= claimRetired {
		return ExitObservation{}, ErrPortCheckUncertain
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.lifetime, cancel)
	defer stop()
	err := checkClaimScope(c.lifetime, c.proof)
	if err == nil {
		err = check.Err()
	}
	if err == nil {
		var now ExitObservation
		observe := c.observe
		if localOnly {
			observe = c.local
		}
		if observe == nil {
			err = ErrPortCheckUncertain
		} else {
			now, err = observe(check, c.proof.Reservation.Ref)
		}
		if err == nil && now.normalized() != c.proof {
			err = ErrPortCheckUncertain
		}
	}
	if err == nil {
		err = check.Err()
	}
	if err == nil {
		err = checkClaimScope(c.lifetime, c.proof)
	}
	if err != nil {
		c.retire()
		return ExitObservation{}, err
	}
	if c.state.Load() >= claimRetired {
		return ExitObservation{}, ErrPortCheckUncertain
	}
	return c.proof, nil
}

func (c *PortClaim) Done() <-chan struct{} { return c.done }

func (c *PortClaim) Close() error {
	if c == nil || c.release == nil {
		return ErrInvalidPortCheck
	}
	if c.state != nil {
		if prior := c.stopClaim(); prior == claimSubmitted || prior == claimSealed {
			return ErrPortCheckUncertain
		}
	}
	return c.release()
}
