package awgports

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
)

func preparePortFixture(namespace uint64, now time.Time) ExitObservation {
	local, peer := netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("10.77.0.2")
	return ExitObservation{
		Reservation: Reservation{Ref: ReservationRef{ID: uuid.New(), Version: 2},
			DeviceID: uuid.New(), LeaseID: uuid.New(), LeaseVersion: 3, LeaseUntil: now.Add(time.Minute),
			LocalIP: local, PeerIP: peer, Transport: "udp", First: 31001, Last: 31002, PeerFirst: 41001},
		Namespace: namespace, NodeID: uuid.New(), Generation: uuid.New(), LinkID: uuid.New(), AttemptID: uuid.New(),
		RouteRevision: 7, PlanDigest: [32]byte{1}, RouteUntil: now.Add(20 * time.Second),
		TableHandle: 4, TunnelIndex: 5, Uplink: 6, UplinkName: "fixture-uplink",
		PeerSelector: netip.PrefixFrom(peer, 32), SNAT: local,
	}
}

func TestPrepareAWGPortRechecksActiveExit(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		before, after         func(*ExitObservation)
		scanErr               error
		want                  error
		wantScans, wantProofs int
		expireDuringScan      bool
	}{
		{name: "exact binding", wantScans: 1, wantProofs: 2},
		{name: "foreign reservation", before: func(v *ExitObservation) { v.Reservation.Ref.ID = uuid.New() }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "stale reservation revision", before: func(v *ExitObservation) { v.Reservation.Ref.Version-- }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "wrong peer", before: func(v *ExitObservation) { v.PeerSelector = netip.MustParsePrefix("10.77.0.3/32") }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "peer subnet", before: func(v *ExitObservation) { v.PeerSelector = netip.MustParsePrefix("10.77.0.0/24") }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "different SNAT", before: func(v *ExitObservation) { v.SNAT = netip.MustParseAddr("192.0.2.11") }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "no usable uplink", before: func(v *ExitObservation) { v.UplinkName = "" }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "peer port range wraps", before: func(v *ExitObservation) { v.Reservation.PeerFirst = 65535 }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "kernel fence missing", before: func(v *ExitObservation) { v.TableHandle = 0 }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "lease expired", before: func(v *ExitObservation) { v.Reservation.LeaseUntil = v.RouteUntil.Add(-time.Minute) }, want: ErrPortCheckUncertain, wantProofs: 1},
		{name: "route generation changed", after: func(v *ExitObservation) { v.Generation = uuid.New() }, want: ErrPortCheckUncertain, wantScans: 1, wantProofs: 2},
		{name: "fence replaced", after: func(v *ExitObservation) { v.TableHandle++ }, want: ErrPortCheckUncertain, wantScans: 1, wantProofs: 2},
		{name: "lease changed", after: func(v *ExitObservation) { v.Reservation.LeaseVersion++ }, want: ErrPortCheckUncertain, wantScans: 1, wantProofs: 2},
		{name: "route revoked", after: func(v *ExitObservation) { v.RouteUntil = time.Time{} }, want: ErrPortCheckUncertain, wantScans: 1, wantProofs: 2},
		{name: "lease expired during scan", expireDuringScan: true, want: ErrPortCheckUncertain, wantScans: 1, wantProofs: 2},
		{name: "port conflict", scanErr: ErrPortConflict, want: ErrPortConflict, wantScans: 1, wantProofs: 1},
		{name: "incomplete dump", scanErr: ErrPortCheckUncertain, want: ErrPortCheckUncertain, wantScans: 1, wantProofs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			original := preparePortFixture(42, now)
			ref := original.Reservation.Ref
			proofs, scans := 0, 0
			err := prepareAWGPort(t.Context(), ref, func(_ context.Context, in ReservationRef) (ExitObservation, error) {
				if in != ref {
					t.Fatal("reservation lookup used different identity")
				}
				proofs++
				v := original
				if proofs == 1 && tc.before != nil {
					tc.before(&v)
				}
				if proofs == 2 && tc.after != nil {
					tc.after(&v)
				}
				return v, nil
			}, func(_ context.Context, ns uint64, ip netip.Addr, transport string, first, last uint16) error {
				scans++
				if proofs != 1 || ns != 42 || ip != original.SNAT || transport != "udp" || first != 31001 || last != 31002 {
					t.Fatal("socket query escaped its proven scope or ran without the first proof")
				}
				if tc.expireDuringScan {
					now = original.Reservation.LeaseUntil
				}
				return tc.scanErr
			}, func() time.Time { return now })
			if !errors.Is(err, tc.want) || scans != tc.wantScans || proofs != tc.wantProofs {
				t.Fatalf("got %v with %d socket checks and %d observations, want %v with %d and %d", err, scans, proofs, tc.want, tc.wantScans, tc.wantProofs)
			}
		})
	}
}

func TestPrepareAWGPortIsolatedSockets(t *testing.T) {
	if os.Getenv("ICESLAB_AWGPORTS_PREPARE_SMOKE") != "1" {
		t.Skip("requires a disposable unprivileged user and network namespace")
	}
	var released ExitObservation
	for _, tc := range []struct {
		name, transport, bind string
		listen, inactive      bool
		want                  error
	}{
		{name: "UDP matching IP", transport: "udp", bind: "192.0.2.10", want: ErrPortConflict},
		{name: "UDP other IP", transport: "udp", bind: "192.0.2.11"},
		{name: "UDP wildcard", transport: "udp", bind: "0.0.0.0", want: ErrPortConflict},
		{name: "TCP LISTEN", transport: "tcp", bind: "192.0.2.10", listen: true, want: ErrPortConflict},
		{name: "TCP bound inactive", transport: "tcp", bind: "192.0.2.10", inactive: true, want: ErrPortConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ns := requireAWGPortSmokeNamespace(t)
			port := openAWGSmokeSocket(t, tc.transport, netip.MustParseAddr(tc.bind), false, tc.listen)
			proof := preparePortFixture(ns, time.Now().UTC())
			proof.Reservation.Transport, proof.Reservation.First, proof.Reservation.Last = tc.transport, port, port
			if tc.name == "UDP matching IP" {
				released = proof
			}
			observations := 0
			err := PrepareAWGPort(t.Context(), proof.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) {
				observations++
				return proof, nil
			})
			if tc.inactive && errors.Is(err, errTCPBoundInactiveUnavailable) {
				if observations != 1 || !errors.Is(err, ErrPortCheckUncertain) {
					t.Fatal("unsupported TCP check did not fail closed")
				}
				t.Skip("BLOCKED: kernel TCP_BOUND_INACTIVE support is unavailable")
			}
			if !errors.Is(err, tc.want) || (tc.want == nil && observations != 2) || (tc.want != nil && observations != 1) {
				t.Fatalf("prepare result %v with %d observations, want %v", err, observations, tc.want)
			}
		})
	}
	t.Run("UDP same binding after close", func(t *testing.T) {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if released.Namespace != requireAWGPortSmokeNamespace(t) {
			t.Fatal("released socket proof belongs to another namespace")
		}
		// The matching socket was closed by its subtest cleanup. Keep the
		// same authority, address and port when checking it again.
		if err := PrepareAWGPort(t.Context(), released.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) {
			return released, nil
		}); err != nil {
			t.Fatalf("checking a released socket: %v", err)
		}
	})
}
