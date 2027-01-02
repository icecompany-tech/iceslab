package awgports

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"runtime"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestAWGPortClaimEarlyTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		c := &PortClaim{done: done, release: func() error { close(done); return nil }}
		deadline := time.Now().UTC().Add(3 * time.Second)
		// Inject a timer wake-up before the absolute cutoff.
		go c.expire(deadline)
		synctest.Wait()
		time.Sleep(3*time.Second - time.Nanosecond)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("released before UTC cutoff")
		default:
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("missed UTC cutoff")
		}
	})
}

func TestAWGPortClaimCloseDuringExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done, returned := make(chan struct{}), make(chan struct{})
		c := &PortClaim{done: done, release: func() error { close(done); return nil }}
		start := time.Now().UTC()
		go func() {
			defer close(returned)
			c.expire(start.Add(time.Minute))
		}()
		synctest.Wait()
		select {
		case <-returned:
			t.Fatal("expiry did not wait")
		default:
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case <-returned:
		default:
			t.Fatal("explicit close did not wake expiry")
		}
		if !time.Now().UTC().Equal(start) {
			t.Fatal("explicit close waited for deadline")
		}
	})
}

func TestAWGPortClaimIsolated(t *testing.T) {
	if os.Getenv("ICESLAB_AWGPORTS_CLAIM_SMOKE") != "1" {
		t.Skip("requires isolated claim lab")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ns := requireAWGPortSmokeNamespace(t)
	base := preparePortFixture(ns, time.Now().UTC())
	local := base.SNAT
	const first = 24011
	bind := func(transport string, ip netip.Addr, port int, wantBusy bool) int {
		t.Helper()
		kind := syscall.SOCK_DGRAM
		if transport == "tcp" {
			kind = syscall.SOCK_STREAM
		}
		fd, err := syscall.Socket(syscall.AF_INET, kind|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal("control socket")
		}
		err = syscall.Bind(fd, &syscall.SockaddrInet4{Addr: ip.As4(), Port: port})
		if wantBusy {
			_ = syscall.Close(fd)
			if !errors.Is(err, syscall.EADDRINUSE) {
				t.Fatal("unprotected port during claim")
			}
			return -1
		}
		if err != nil {
			_ = syscall.Close(fd)
			t.Fatal("port did not return to pool")
		}
		return fd
	}
	free := func(p string) {
		t.Helper()
		for i := range 3 {
			_ = syscall.Close(bind(p, local, first+i, false))
		}
	}
	for _, protocol := range []string{"tcp", "udp"} {
		other := "tcp"
		if protocol == "tcp" {
			other = "udp"
		}
		proof := base
		proof.Reservation.First, proof.Reservation.Last, proof.Reservation.Transport = first, first+2, protocol
		ref := proof.Reservation.Ref
		observe := func(context.Context, ReservationRef) (ExitObservation, error) { return proof, nil }
		// A TCP socket between bind and listen is invisible to some kernels'
		// diagnostics. A competing exclusive bind must still see it.
		fd := bind(protocol, local, first+2, false)
		c, err := ClaimAWGPort(t.Context(), ref, observe)
		if c != nil || !errors.Is(err, ErrPortConflict) {
			t.Fatal("last-port conflict accepted")
		}
		for i := range 2 {
			_ = syscall.Close(bind(protocol, local, first+i, false))
		}
		// Bypass INET_DIAG for this check. The final bind must fail after
		// both preceding ports were free, even on a kernel that lists fd.
		q, err := newPortQuery(local, protocol, first, first+2)
		if err != nil {
			t.Fatal("range query")
		}
		partial, err := bindPortRange(t.Context(), q)
		if partial != nil || !errors.Is(err, ErrPortConflict) || portDescriptors.Load() != 0 {
			t.Fatal("partial bind rollback")
		}
		bind(protocol, local, first+2, true)
		for i := range 2 {
			_ = syscall.Close(bind(protocol, local, first+i, false))
		}
		_ = syscall.Close(fd)
		free(protocol)
		calls := 0
		changed := func(ctx context.Context, ref ReservationRef) (ExitObservation, error) {
			calls++
			next := proof
			if calls == 2 {
				for i := range 3 {
					bind(protocol, local, first+i, true)
				}
				next.TableHandle++
			}
			return next, nil
		}
		if c, err := ClaimAWGPort(t.Context(), ref, changed); c != nil || !errors.Is(err, ErrPortCheckUncertain) || calls != 2 {
			t.Fatal("changed route accepted")
		}
		free(protocol)
		// Failed authorization after all binds must unwind every socket.
		lost := errors.New("test authority lost")
		calls = 0
		afterBind := func(ctx context.Context, key ReservationRef) (ExitObservation, error) {
			calls++
			if calls == 2 {
				for i := range 3 {
					bind(protocol, local, first+i, true)
				}
				return ExitObservation{}, lost
			}
			return observe(ctx, key)
		}
		if c, err := ClaimAWGPort(t.Context(), ref, afterBind); c != nil || !errors.Is(err, lost) || calls != 2 {
			t.Fatal("lost authority accepted")
		}
		free(protocol)
		// Cancellation must release the range even while the second
		// authority call is still blocked and has not returned an error.
		pending, abort := context.WithCancel(t.Context())
		calls = 0
		blocked := func(ctx context.Context, key ReservationRef) (ExitObservation, error) {
			calls++
			if calls == 2 {
				for i := range 3 {
					bind(protocol, local, first+i, true)
				}
				abort()
				deadline := time.Now().Add(time.Second)
				for portDescriptors.Load() != 0 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if portDescriptors.Load() != 0 {
					t.Fatal("cancelled recheck retained ports")
				}
				free(protocol)
			}
			return proof, nil
		}
		c, err = ClaimAWGPort(pending, ref, blocked)
		abort()
		if c != nil || !errors.Is(err, context.Canceled) || calls != 2 {
			t.Fatal("cancelled recheck returned a claim")
		}
		checkAWGClaimRace(t, proof)
		free(protocol)
		ctx, cancel := context.WithCancel(t.Context())
		c, err = ClaimAWGPort(ctx, ref, observe)
		if err != nil || c == nil {
			cancel()
			t.Fatal("valid range rejected")
		}
		for i := range 3 {
			bind(protocol, local, first+i, true)
			bind(protocol, netip.IPv4Unspecified(), first+i, true)
			_ = syscall.Close(bind(other, local, first+i, false))
			_ = syscall.Close(bind(protocol, netip.MustParseAddr("192.0.2.11"), first+i, false))
		}
		if duplicate, err := ClaimAWGPort(ctx, ref, observe); duplicate != nil || !errors.Is(err, ErrPortConflict) {
			cancel()
			t.Fatal("concurrent claim accepted")
		}
		original := proof
		zone := time.FixedZone("fixture", 3600)
		proof.RouteUntil = proof.RouteUntil.In(zone)
		proof.Reservation.LeaseUntil = proof.Reservation.LeaseUntil.In(zone)
		if got, err := c.Check(ctx); err != nil || got != original {
			cancel()
			t.Fatal("valid claim changed")
		}
		cancel()
		select {
		case <-c.Done():
		case <-time.After(time.Second):
			t.Fatal("cancelled claim not released")
		}
		if _, err := c.Check(t.Context()); err == nil {
			t.Fatal("closed claim reusable")
		}
		if err := c.Close(); err != nil {
			t.Fatal("second close")
		}
		free(protocol)
		c, err = ClaimAWGPort(t.Context(), ref, observe)
		if err != nil {
			t.Fatal("reacquire")
		}
		proof.Reservation.LeaseVersion++
		if got, err := c.Check(t.Context()); !errors.Is(err, ErrPortCheckUncertain) || got != (ExitObservation{}) {
			t.Fatal("stale authority returned")
		}
		free(protocol)
		proof.Namespace++
		if c, err := ClaimAWGPort(t.Context(), ref, observe); c != nil || !errors.Is(err, ErrPortCheckUncertain) {
			t.Fatal("foreign namespace accepted")
		}
		free(protocol)
	}
	base.Reservation.First, base.Reservation.Last = 65535, 65535
	base.RouteUntil = time.Now().UTC().Truncate(time.Second).Add(2 * time.Second)
	c, err := ClaimAWGPort(t.Context(), base.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return base, nil })
	if err != nil {
		t.Fatal("last numeric port")
	}
	bind("udp", local, 65535, true)
	select {
	case <-c.Done():
		if time.Now().Before(base.RouteUntil) {
			t.Fatal("premature deadline")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("expired claim retained")
	}
	_ = syscall.Close(bind("udp", local, 65535, false))
	if portDescriptors.Load() != 0 {
		t.Fatal("claim descriptor leak")
	}
}

func checkAWGClaimRace(t *testing.T, proof ExitObservation) {
	t.Helper()
	type outcome struct {
		claim *PortClaim
		err   error
	}
	ready, start := make(chan struct{}, 2), make(chan struct{})
	results := make(chan outcome, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for i := range 2 {
		go func() {
			contender := proof
			contender.Reservation.Ref.ID[0] ^= byte(i)
			first := true
			c, err := ClaimAWGPort(ctx, contender.Reservation.Ref, func(ctx context.Context, key ReservationRef) (ExitObservation, error) {
				if first {
					first = false
					ready <- struct{}{}
					select {
					case <-start:
					case <-ctx.Done():
						return ExitObservation{}, ctx.Err()
					}
				}
				return contender, nil
			})
			results <- outcome{c, err}
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("claim contenders not ready")
		}
	}
	close(start)
	var winner *PortClaim
	for range 2 {
		select {
		case result := <-results:
			if result.claim == nil {
				if !errors.Is(result.err, ErrPortConflict) {
					t.Fatal("unexplained rejection")
				}
			} else if result.err != nil || winner != nil {
				t.Fatal("multiple range holders")
			} else {
				winner = result.claim
			}
		case <-ctx.Done():
			t.Fatal("claim contenders stalled")
		}
	}
	if winner == nil {
		t.Fatal("no winner")
	}
	if _, err := winner.Check(ctx); err != nil {
		t.Fatal("winner lost ownership")
	}
	// An old copy must not close a later holder's descriptors.
	copyOfWinner := *winner
	if winner.Close() != nil {
		t.Fatal("release winner")
	}
	next, err := ClaimAWGPort(ctx, proof.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return proof, nil })
	if err != nil || copyOfWinner.Close() != nil {
		t.Fatal("reclaim after race")
	}
	if c, err := ClaimAWGPort(ctx, proof.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return proof, nil }); c != nil || !errors.Is(err, ErrPortConflict) {
		t.Fatal("prior holder released new claim")
	}
	if next.Close() != nil || portDescriptors.Load() != 0 {
		t.Fatal("claim descriptor budget not restored")
	}
}
