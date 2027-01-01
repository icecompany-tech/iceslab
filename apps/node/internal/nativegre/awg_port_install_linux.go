package nativegre

import (
	"context"
	"encoding/hex"
	"net/netip"
	"strconv"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

// AWGPortLookup must resolve a committed, applying reservation and its
// current device grant, exit lease and route from an independent source.
// The lookup key deliberately excludes the proposed addresses, ports,
// installation and route. Never reconstruct a grant from an install RPC.
type AWGPortLookup func(context.Context, awgports.ReservationRef) (AWGPortGrant, error)

type AWGPortGrant struct {
	Installation uuid.UUID
	Reservation  awgports.Reservation
	Fence        NativeGREFence
}

// MatchesInstall compares the independent observation with every field
// that identifies the mapping and its route. The two RPC nonces differ.
func (grant AWGPortGrant) MatchesInstall(q awgports.InstallCommand) bool {
	r, f := grant.Reservation, grant.Fence
	key := awgports.ReservationRef{ID: q.Reservation, Version: q.Version}
	return q.Valid(false) && !(grant.Installation != q.Installation || r.Ref != key || r.DeviceID != q.Device || r.LeaseID != q.Lease || r.LeaseVersion != q.LeaseVersion ||
		r.LocalIP != q.Local || r.PeerIP != q.Peer || r.Transport != q.Transport || r.First != q.First || r.Last != q.Last || r.PeerFirst != q.PeerFirst ||
		f.Side != NativeGREExit || f.NodeID != q.Node || f.Generation != q.Generation || f.LinkID != q.Link || f.AttemptID != q.Attempt ||
		f.Revision != strconv.FormatUint(q.Revision, 10) || f.PlanSHA256 != q.Plan || f.ValidUntil.Unix() != q.Until || f.ValidUntil.After(r.LeaseUntil))
}

// PortInstaller binds local claims to the controller that owns this
// recovered executor. The command only selects a reservation to verify.
func (r *RecoveredExecutor) PortInstaller(c *Control, lookup AWGPortLookup) (func(context.Context, awgports.InstallCommand) (*awgports.PortClaim, error), error) {
	if r == nil || !c.Configured() || c.executor != r.Executor || lookup == nil {
		return nil, ErrNativeGREUnready
	}
	b, _, err := r.awgPortBackend()
	if err != nil || b.path == nil {
		return nil, ErrNativeGREUnready
	}
	return func(ctx context.Context, q awgports.InstallCommand) (*awgports.PortClaim, error) {
		if !q.Valid(false) || r.Executor != c.executor || c.executor.local.NodeID != q.Node || c.executor.local.Generation != q.Generation {
			return nil, ErrNativeGREConflict
		}
		ref := awgports.ReservationRef{ID: q.Reservation, Version: q.Version}
		observe, err := r.awgPortObserver(c.portAuthority(q, lookup))
		if err != nil {
			return nil, err
		}
		return awgports.ClaimAWGPortWithLocalCheck(ctx, ref, observe, func(ctx context.Context, o awgports.ExitObservation) (awgports.ExitObservation, error) {
			return r.recheckPortExit(ctx, c, o)
		})
	}, nil
}

// PortClaim invokes this again after binding and while staging and arming.
// Rebuild from fresh admission and local inventory on every invocation.
// The kernel witness, journal, RPDB, and socket checks follow in ClaimAWGPort.
func (c *Control) portAuthority(q awgports.InstallCommand, lookup AWGPortLookup) AWGPortAuthority {
	return func(ctx context.Context, key awgports.ReservationRef) (awgports.Reservation, Drawing, error) {
		var empty awgports.Reservation
		if ctx.Err() != nil || key.ID != q.Reservation || key.Version != q.Version {
			return empty, Drawing{}, ErrNativeGREUnready
		}
		grant, err := lookup(ctx, key)
		if err != nil || ctx.Err() != nil {
			return empty, Drawing{}, ErrNativeGREUnready
		}
		if !grant.MatchesInstall(q) {
			return empty, Drawing{}, ErrNativeGREConflict
		}
		return c.localPortDrawing(ctx, grant.Reservation, grant.Fence)
	}
}

// Re-read local admission, topology, journal, RPDB and open fence against
// the original proof. This readback has no authority to issue a reservation.
func (r *RecoveredExecutor) recheckPortExit(ctx context.Context, c *Control, o awgports.ExitObservation) (awgports.ExitObservation, error) {
	var empty awgports.ExitObservation
	b, f, err := r.awgPortBackend()
	if err != nil || b.path == nil || !c.Configured() || c.executor != r.Executor {
		return empty, ErrNativeGREUnready
	}
	fence := NativeGREFence{Side: NativeGREExit, NodeID: o.NodeID, Generation: o.Generation, LinkID: o.LinkID, AttemptID: o.AttemptID,
		Revision: strconv.FormatUint(o.RouteRevision, 10), PlanSHA256: hex.EncodeToString(o.PlanDigest[:]), ValidUntil: o.RouteUntil}
	reservation, drawing, err := c.localPortDrawing(ctx, o.Reservation, fence)
	if err != nil {
		return empty, err
	}
	return r.observeAWGPortExit(ctx, b.routes, f, o.Reservation.Ref, reservation, copyProbeDrawing(drawing))
}

func (c *Control) localPortDrawing(ctx context.Context, r awgports.Reservation, f NativeGREFence) (awgports.Reservation, Drawing, error) {
	var empty awgports.Reservation
	a, owner, err := c.admit(ctx, f)
	if err != nil {
		return empty, Drawing{}, err
	}
	if len(a.Plan.Policies) != 1 || a.Plan.Policies[0].Source != netip.PrefixFrom(r.PeerIP, 32) || a.Plan.Policies[0].SNAT != r.LocalIP {
		return empty, Drawing{}, ErrNativeGREConflict
	}
	d, _, err := c.executor.draw(ctx, owner, a.Plan, a.Pair, a.Peer)
	if err != nil {
		return empty, Drawing{}, err
	}
	if ctx.Err() != nil || !c.executor.now().Before(f.ValidUntil) {
		return empty, Drawing{}, ErrNativeGREUnready
	}
	return r, d, nil
}
