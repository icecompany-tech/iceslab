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
	ref, err := awgdevices.ResolveDeviceTarget(ctx, tx, r.DeviceID)
	if err != nil || ref.DeliveryRevision != r.DeliveryRevision || ref.DeviceRevision != r.DeviceRevision {
		return awgports.Status{}, false, productaccess.ErrConflict
	}
	err = subscribers.LockAWGDeviceAccess(ctx, tx, ref.OwnerID, ref.ProfileID, ref.BindingID, ref.NodeID)
	if err != nil {
		if errors.Is(err, subscribers.ErrAWGDeviceAccessBusy) || errors.Is(err, subscribers.ErrAWGDeviceAccessDenied) {
			return awgports.Status{}, false, productaccess.ErrConflict
		}
		return awgports.Status{}, false, fmt.Errorf("lock device access: %w", err)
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
