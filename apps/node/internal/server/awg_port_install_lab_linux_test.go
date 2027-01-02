package server

import (
	"context"
	"encoding/hex"
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

// Synthetic GRE authority only. Fix the disposable topology independently
// of the transmitted plan. Mapping and route IDs come through pinned mTLS.
func portFixtureClaim(ctx context.Context, q awgports.InstallCommand, lookup nativegre.AWGPortLookup) (*awgports.PortClaim, error) {
	if q.Local.String() != "10.77.0.11" || q.Peer.String() != "10.66.66.2" || q.First != 24011 || q.Last != 24012 || q.PeerFirst != 24011 ||
		q.Until > time.Now().Unix()+30 {
		return nil, awgports.ErrInvalidPortCheck
	}
	raw, err := hex.DecodeString(q.Plan)
	if err != nil || len(raw) != 32 {
		return nil, awgports.ErrInvalidPortCheck
	}
	ref := awgports.ReservationRef{ID: q.Reservation, Version: 2}
	until := time.Unix(q.Until, 0).UTC()
	observe := func(check context.Context, key awgports.ReservationRef) (awgports.ExitObservation, error) {
		r := awgports.Reservation{Ref: ref, DeviceID: q.Device, LeaseID: q.Lease, LeaseVersion: q.LeaseVersion, LeaseUntil: until,
			LocalIP: q.Local, PeerIP: q.Peer, Transport: q.Transport, First: q.First, Last: q.Last, PeerFirst: q.PeerFirst}
		route := until
		if lookup != nil {
			grant, err := lookup(check, key)
			if err != nil || !grant.MatchesInstall(q) {
				return awgports.ExitObservation{}, awgports.ErrPortCheckUncertain
			}
			r, route = grant.Reservation, grant.Fence.ValidUntil
		}
		if key != ref {
			return awgports.ExitObservation{}, awgports.ErrPortCheckUncertain
		}
		return fixturePortExit(q, r, route, [32]byte(raw))
	}
	return awgports.ClaimAWGPortWithLocalCheck(ctx, ref, observe, func(_ context.Context, o awgports.ExitObservation) (awgports.ExitObservation, error) {
		return fixturePortExit(q, o.Reservation, o.RouteUntil, [32]byte(raw))
	})
}

func fixturePortExit(q awgports.InstallCommand, r awgports.Reservation, route time.Time, plan [32]byte) (awgports.ExitObservation, error) {
	info, e := os.Stat("/proc/thread-self/ns/net")
	up, u := net.InterfaceByName("br0")
	tunnel, v := net.InterfaceByName("rsa0")
	if e != nil || u != nil || v != nil || up.Flags&net.FlagUp == 0 || tunnel.Flags&net.FlagUp == 0 {
		return awgports.ExitObservation{}, awgports.ErrPortCheckUncertain
	}
	return awgports.ExitObservation{
		Reservation: r,
		Namespace:   info.Sys().(*syscall.Stat_t).Ino, NodeID: q.Node, Generation: q.Generation, LinkID: q.Link, AttemptID: q.Attempt,
		RouteRevision: q.Revision, PlanDigest: plan, RouteUntil: route, TableHandle: 4, TunnelIndex: tunnel.Index, Uplink: up.Index,
		UplinkName: up.Name, PeerSelector: netip.PrefixFrom(q.Peer, 32), SNAT: q.Local,
	}, nil
}

type portLabDispatch struct {
	Generation, Installation uuid.UUID
	Request                  struct{ ID uuid.UUID }
}
