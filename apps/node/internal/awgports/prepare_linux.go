package awgports

import (
	"context"
	"math"
	"net/netip"
	"time"

	"github.com/google/uuid"
)

// ReservationRef is the only input supplied by the caller. The observer
// must resolve the matching live reservation rather than echo request values.
type ReservationRef struct {
	ID      uuid.UUID
	Version int64
}

type Reservation struct {
	Ref                    ReservationRef
	DeviceID, LeaseID      uuid.UUID
	LeaseVersion           int64
	LeaseUntil             time.Time
	LocalIP, PeerIP        netip.Addr
	Transport              string
	First, Last, PeerFirst uint16
}

// ExitObservation binds one live reservation to the physical, active exit.
// A snapshot is useful only while all of its identities and deadlines agree.
type ExitObservation struct {
	Reservation                           Reservation
	Namespace                             uint64
	NodeID, Generation, LinkID, AttemptID uuid.UUID
	RouteRevision                         uint64
	PlanDigest                            [32]byte
	RouteUntil                            time.Time
	TableHandle                           uint64
	TunnelIndex, Uplink                   int
	UplinkName                            string
	PeerSelector                          netip.Prefix
	SNAT                                  netip.Addr
}

type ObserveExit func(context.Context, ReservationRef) (ExitObservation, error)

// PrepareAWGPort checks a single authorized range against the real local
// socket inventory, between two independent observations. Success is only
// a point-in-time check. It neither reserves sockets nor applies a rule.
func PrepareAWGPort(ctx context.Context, ref ReservationRef, observe ObserveExit) error {
	return prepareAWGPort(ctx, ref, observe, CheckLocalPorts, time.Now)
}

func prepareAWGPort(ctx context.Context, ref ReservationRef, observe ObserveExit,
	check func(context.Context, uint64, netip.Addr, string, uint16, uint16) error, now func() time.Time,
) error {
	if ref.ID == uuid.Nil || ref.Version <= 0 || observe == nil {
		return ErrInvalidPortCheck
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	before, err := observe(ctx, ref)
	if err != nil {
		return err
	}
	before = before.normalized()
	at := now()
	if !before.valid(ref, at) {
		return ErrPortCheckUncertain
	}
	cutoff := before.RouteUntil.Truncate(time.Second)
	ctx, cancel = context.WithTimeout(ctx, cutoff.Sub(at))
	defer cancel()
	reservation := before.Reservation
	if err := check(ctx, before.Namespace, reservation.LocalIP, reservation.Transport, reservation.First, reservation.Last); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	after, err := observe(ctx, ref)
	if err != nil {
		return err
	}
	after = after.normalized()
	if before != after || !after.valid(ref, now()) {
		return ErrPortCheckUncertain
	}
	return ctx.Err()
}

func (o ExitObservation) normalized() ExitObservation {
	o.RouteUntil = o.RouteUntil.UTC()
	o.Reservation.LeaseUntil = o.Reservation.LeaseUntil.UTC()
	return o
}

func (o ExitObservation) valid(ref ReservationRef, now time.Time) bool {
	r := o.Reservation
	if ref.ID == uuid.Nil || ref.Version <= 0 || r.Ref != ref || r.DeviceID == uuid.Nil || r.LeaseID == uuid.Nil || r.LeaseVersion <= 0 ||
		!now.Before(r.LeaseUntil) || o.RouteUntil.After(r.LeaseUntil) ||
		!now.Add(500*time.Millisecond).Before(o.RouteUntil.Truncate(time.Second)) ||
		!publicationIPv4(r.LocalIP) || !publicationIPv4(r.PeerIP) || r.LocalIP == r.PeerIP ||
		r.First == 0 || r.Last < r.First || r.PeerFirst == 0 ||
		int(r.PeerFirst)+int(r.Last)-int(r.First) > math.MaxUint16 ||
		(r.Transport != "tcp" && r.Transport != "udp") {
		return false
	}
	return o.Namespace != 0 && o.NodeID != uuid.Nil && o.Generation != uuid.Nil &&
		o.LinkID != uuid.Nil && o.AttemptID != uuid.Nil && o.RouteRevision > 0 &&
		o.RouteRevision <= math.MaxInt64 && o.PlanDigest != [32]byte{} &&
		o.TableHandle != 0 && o.TunnelIndex > 0 && o.TunnelIndex <= math.MaxInt32 &&
		o.Uplink > 0 && o.Uplink <= math.MaxInt32 && o.Uplink != o.TunnelIndex && o.UplinkName != "" &&
		o.PeerSelector == netip.PrefixFrom(r.PeerIP, 32) && o.SNAT == r.LocalIP
}

func publicationIPv4(addr netip.Addr) bool {
	return addr.Is4() && addr.IsGlobalUnicast() && addr.As4()[0] > 0 && addr.As4()[0] < 240
}
