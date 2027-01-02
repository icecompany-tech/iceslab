package app

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

func reserveDevicePorts(ctx context.Context, tx pgx.Tx, r awgports.Request) (awgports.Status, bool, error) {
	locked, err := productaccess.TryLock(ctx, tx)
	if err != nil {
		return awgports.Status{}, false, fmt.Errorf("lock product changes: %w", err)
	}
	if !locked {
		return awgports.Status{}, false, productaccess.ErrConflict
	}
	ref, err := lockDevicePortAccess(ctx, tx, r)
	if err != nil {
		return awgports.Status{}, false, err
	}
	link, err := peerLink(ref.Identity)
	if err != nil {
		return awgports.Status{}, false, productaccess.ErrConflict
	}
	// Discovery only selects lock targets. Read both proofs again after locking.
	plan, _, err := nativegre.ReadActiveAWGRoute(ctx, tx, link, time.Now().UTC())
	if err != nil || plan.AttemptID != r.AttemptID {
		return awgports.Status{}, false, productaccess.ErrConflict
	}
	status, created, err := awgports.Reserve(ctx, tx, r, link, plan.PairID, func(ctx context.Context, tx pgx.Tx, now time.Time) (awgports.Proof, error) {
		return authorizeAWGPorts(ctx, tx, link, ref, r, now)
	})
	if err != nil {
		return awgports.Status{}, false, fmt.Errorf("reserve AWG device ports: %w", err)
	}
	return status, created, nil
}

// ResolveAWGPortPreparation reauthorizes an exact reserved port range in the
// caller's short Read Committed transaction. Roll back on error. The returned
// proof does not authorize an agent call after the transaction has ended.
func ResolveAWGPortPreparation(ctx context.Context, tx pgx.Tx, deviceID, reservationID uuid.UUID, expectedVersion int64) (awgports.Request, awgports.Proof, error) {
	if tx == nil || deviceID == uuid.Nil || reservationID == uuid.Nil || expectedVersion <= 0 {
		return awgports.Request{}, awgports.Proof{}, productaccess.ErrInvalid
	}
	r, proof, err := awgports.ReadPreparation(ctx, tx, deviceID, reservationID, expectedVersion)
	if errors.Is(err, awgports.ErrChanged) {
		return awgports.Request{}, awgports.Proof{}, productaccess.ErrConflict
	}
	if err != nil {
		return awgports.Request{}, awgports.Proof{}, fmt.Errorf("read AWG port preparation: %w", err)
	}
	ref, err := lockDevicePortAccess(ctx, tx, r)
	if err != nil {
		return awgports.Request{}, awgports.Proof{}, err
	}
	link, err := peerLink(ref.Identity)
	if err != nil || proof.LinkID != link {
		return awgports.Request{}, awgports.Proof{}, productaccess.ErrConflict
	}
	err = awgports.CheckPreparation(ctx, tx, r, proof, expectedVersion, func(ctx context.Context, tx pgx.Tx, now time.Time) (awgports.Proof, error) {
		return authorizeAWGPorts(ctx, tx, link, ref, r, now)
	})
	if errors.Is(err, awgports.ErrChanged) {
		return awgports.Request{}, awgports.Proof{}, productaccess.ErrConflict
	}
	if err != nil {
		return awgports.Request{}, awgports.Proof{}, fmt.Errorf("reauthorize AWG port preparation: %w", err)
	}
	return r, proof, nil
}

// BeginAWGPortApplication rechecks access and records the dispatch barrier.
// The caller must commit before contacting the agent and roll back on error.
func BeginAWGPortApplication(ctx context.Context, tx pgx.Tx, device, id uuid.UUID, expected int64) (awgports.Publication, error) {
	request, proof, err := ResolveAWGPortPreparation(ctx, tx, device, id, expected)
	if err != nil {
		return awgports.Publication{}, err
	}
	plan, _, err := nativegre.ReadActiveAWGRoute(ctx, tx, proof.LinkID, time.Now().UTC())
	if err != nil || plan.Exit.NodeID != proof.ExitNodeID || plan.AttemptID != request.AttemptID {
		return awgports.Publication{}, productaccess.ErrConflict
	}
	digest, err := plan.Digest()
	if err != nil {
		return awgports.Publication{}, fmt.Errorf("digest AWG port route: %w", err)
	}
	installation, err := uuid.NewRandom()
	if err != nil {
		return awgports.Publication{}, fmt.Errorf("identify AWG port installation: %w", err)
	}
	p := awgports.Publication{Request: request, Proof: proof, Generation: plan.Exit.Generation, RouteDigest: digest, Installation: installation}
	if err = awgports.Dispatch(ctx, tx, p); err != nil {
		return awgports.Publication{}, fmt.Errorf("dispatch AWG port: %w", err)
	}
	return p, nil
}

func lockDevicePortAccess(ctx context.Context, tx pgx.Tx, r awgports.Request) (awgdevices.PeerRef, error) {
	ref, err := awgdevices.ResolveDeviceTarget(ctx, tx, r.DeviceID)
	if err != nil || ref.DeliveryRevision != r.DeliveryRevision || ref.DeviceRevision != r.DeviceRevision {
		return awgdevices.PeerRef{}, productaccess.ErrConflict
	}
	err = subscribers.LockAWGDeviceAccess(ctx, tx, ref.OwnerID, ref.ProfileID, ref.BindingID, ref.NodeID)
	if errors.Is(err, subscribers.ErrAWGDeviceAccessBusy) || errors.Is(err, subscribers.ErrAWGDeviceAccessDenied) {
		return awgdevices.PeerRef{}, productaccess.ErrConflict
	}
	if err != nil {
		return awgdevices.PeerRef{}, fmt.Errorf("lock device access: %w", err)
	}
	return ref, nil
}

func authorizeAWGPorts(ctx context.Context, tx pgx.Tx, link uuid.UUID, ref awgdevices.PeerRef, r awgports.Request, now time.Time) (awgports.Proof, error) {
	current, err := awgdevices.ResolveDeviceTarget(ctx, tx, r.DeviceID)
	if err != nil || current != ref {
		return awgports.Proof{}, productaccess.ErrConflict
	}
	plan, b, err := nativegre.ReadActiveAWGRoute(ctx, tx, link, now)
	if err != nil || plan.AttemptID != r.AttemptID || plan.Revision != strconv.FormatInt(r.RouteRevision, 10) ||
		b.DeviceID != ref.DeviceID || b.OwnerID != ref.OwnerID || b.ProfileID != ref.ProfileID || b.BindingID != ref.BindingID ||
		b.DeviceRevision != r.DeviceRevision || b.DeliveryRevision != r.DeliveryRevision || b.GrantVersion != r.GrantVersion {
		return awgports.Proof{}, productaccess.ErrConflict
	}
	inv, ok, err := addressinventory.ReadLocked(ctx, tx, plan.Exit.NodeID)
	if err != nil {
		return awgports.Proof{}, fmt.Errorf("lock exit inventory: %w", err)
	}
	if !ok || inv.Status != "ready" {
		return awgports.Proof{}, productaccess.ErrConflict
	}
	rule := plan.Policies[0]
	want := AWGPeerRoute{Peer: ref, ProductID: b.ProductID, LeaseID: b.LeaseID, LeaseVersion: b.LeaseVersion, GrantVersion: b.GrantVersion,
		PairID: plan.PairID, PairVersion: b.PairVersion, Entry: plan.Entry, Exit: plan.Exit, ValidUntil: plan.ValidUntil,
		EntryTable: rule.EntryTable, EntryPriority: rule.EntryPriority, ExitTable: rule.ExitTable, ExitPriority: rule.ExitPriority}
	var policy wire.NativeGREPolicy
	// ErrPeerRevision may retain a neighbor route. It cannot authorize a new listener.
	if err := resolveAWGPolicy(ctx, tx, want, now, &policy); err != nil || policy != rule {
		return awgports.Proof{}, productaccess.ErrConflict
	}
	for _, address := range inv.Addresses {
		if !address.Up || address.State != "confirmed" || address.LocalIP != rule.SNAT.String() {
			continue
		}
		public, err := netip.ParseAddr(address.PublicIP)
		id, valid := awgGrantID(address.ID)
		if err != nil || !public.Is4() || !valid {
			return awgports.Proof{}, productaccess.ErrConflict
		}
		return awgports.Proof{LinkID: link, PairID: plan.PairID, PairVersion: b.PairVersion, OwnerID: b.OwnerID, ProfileID: b.ProfileID, BindingID: b.BindingID,
			EntryNodeID: plan.Entry.NodeID, ExitNodeID: plan.Exit.NodeID, ProductID: b.ProductID, LeaseID: b.LeaseID, LeaseVersion: b.LeaseVersion,
			AddressID: id, PublicIP: public, LocalIP: rule.SNAT, PeerIP: rule.Source.Addr(), RouteDeadline: plan.ValidUntil.UTC().Truncate(time.Second)}, nil
	}
	return awgports.Proof{}, productaccess.ErrConflict
}
