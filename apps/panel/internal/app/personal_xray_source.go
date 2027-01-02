package app

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

var errPersonalXrayUnavailable = errors.New("personal Xray source unavailable")

// ResolvePersonalXraySource checks a personal binding immediately before apply.
// The result is a local bind address only. It never authorizes Direct delivery.
func ResolvePersonalXraySource(ctx context.Context, pool *pgxpool.Pool, userID, bindingID, nodeID uuid.UUID, snapshot wire.AddressSnapshot, now time.Time) (netip.Addr, error) {
	if pool == nil || userID == uuid.Nil || bindingID == uuid.Nil || nodeID == uuid.Nil ||
		snapshot.NodeID != nodeID.String() || now.IsZero() || ctx.Err() != nil {
		return netip.Addr{}, errPersonalXrayUnavailable
	}

	observed, err := time.Parse(time.RFC3339Nano, snapshot.ObservedAt)
	if err != nil {
		return netip.Addr{}, errPersonalXrayUnavailable
	}

	// The grant, lease and inventory must all belong to one database snapshot.
	var source exitrights.PersonalSource
	var grantExpiry time.Time
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err = pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
		if current := time.Now().UTC(); current.After(now) {
			now = current
		}
		var grant productaccess.Assignment
		var checkErr error
		grant, source, checkErr = personalXrayEvidence(ctx, tx, userID, bindingID, nodeID, snapshot, now)
		grantExpiry = grant.ExpiresAt
		return checkErr
	})
	if err != nil || ctx.Err() != nil {
		// Database errors can contain private identifiers and addresses.
		return netip.Addr{}, errPersonalXrayUnavailable
	}
	// A lease or a shorter assignment may have expired during the read or commit.
	if current := time.Now().UTC(); current.After(now) {
		now = current
	}
	addr, ok := personalXrayLocal(source, grantExpiry, now)
	if !ok || !observed.After(now.Add(-addressinventory.MaxAge)) {
		return netip.Addr{}, errPersonalXrayUnavailable
	}
	return addr, nil
}

func personalXrayEvidence(ctx context.Context, tx pgx.Tx, userID, bindingID, nodeID uuid.UUID, snapshot wire.AddressSnapshot, now time.Time) (productaccess.Assignment, exitrights.PersonalSource, error) {
	grant, err := subscribers.PersonalSourceGrant(ctx, tx, userID, bindingID, nodeID, now)
	if err != nil {
		return productaccess.Assignment{}, exitrights.PersonalSource{}, personalXrayError(err)
	}
	if grant.UserID != userID || grant.SquadID != uuid.Nil || grant.Denied || grant.Revoked ||
		grant.ID == uuid.Nil || grant.Version <= 0 || grant.ProductID == uuid.Nil || grant.LeaseID == uuid.Nil || grant.LeaseVersion <= 0 {
		return productaccess.Assignment{}, exitrights.PersonalSource{}, subscribers.ErrPersonalSourceDenied
	}
	var source exitrights.PersonalSource
	if productaccess.IsSharedTicket(grant.LeaseID) {
		source, err = membership.ResolveSharedTicket(ctx, tx, grant, bindingID, nodeID, snapshot, now)
	} else {
		source, err = exitrights.ResolvePersonalSource(ctx, tx, grant.LeaseID, grant.LeaseVersion, grant.ProductID, userID, nodeID, snapshot, now)
	}
	if err != nil {
		return productaccess.Assignment{}, exitrights.PersonalSource{}, personalXrayError(err)
	}
	// An observed address alone cannot override a failed poll, the first
	// confirmed address or the operator's current expected IP.
	stored, found, err := addressinventory.New(tx).Read(ctx, nodeID, now)
	if err != nil {
		return productaccess.Assignment{}, exitrights.PersonalSource{}, personalXrayError(err)
	}
	if !found || !personalInventoryMatches(stored, snapshot, source) {
		return productaccess.Assignment{}, exitrights.PersonalSource{}, subscribers.ErrPersonalSourceDenied
	}
	return grant, source, nil
}

// Keep a policy refusal distinct from a transient store error without
// propagating database details, addresses or subscriber credentials.
func personalXrayError(err error) error {
	if errors.Is(err, subscribers.ErrPersonalSourceDenied) || errors.Is(err, addressinventory.ErrInventoryChanged) ||
		errors.Is(err, exitrights.ErrNoAccess) || errors.Is(err, exitrights.ErrInvalidRequest) ||
		errors.Is(err, exitrights.ErrInvalidSnapshot) || errors.Is(err, exitrights.ErrConflict) ||
		errors.Is(err, exitrights.ErrIPMismatch) || errors.Is(err, exitrights.ErrUnconfirmed) {
		return subscribers.ErrPersonalSourceDenied
	}
	return errPersonalXrayUnavailable
}

func personalXrayLocal(source exitrights.PersonalSource, grantExpiry, now time.Time) (netip.Addr, bool) {
	if source.AddressID == "" || source.PublicIP == "" || !now.Before(source.ExpiresAt) ||
		(!grantExpiry.IsZero() && !now.Before(grantExpiry)) {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(source.LocalIP)
	if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() || addr.String() != source.LocalIP {
		return netip.Addr{}, false
	}
	// IsGlobalUnicast also accepts the reserved 0/8 and 240/4 ranges.
	if first := addr.As4()[0]; first == 0 || first >= 240 {
		return netip.Addr{}, false
	}
	return addr, true
}

func personalInventoryMatches(stored addressinventory.Inventory, snapshot wire.AddressSnapshot, source exitrights.PersonalSource) bool {
	if stored.Status != "ready" || stored.NodeID != snapshot.NodeID || stored.Generation != snapshot.Generation ||
		stored.Revision != snapshot.Revision || stored.ObservedAt != snapshot.ObservedAt ||
		len(stored.Addresses) != len(snapshot.Addresses) {
		return false
	}
	found := false
	for _, a := range stored.Addresses {
		if a.ID != source.AddressID && a.LocalIP != source.LocalIP && a.PublicIP != source.PublicIP {
			continue
		}
		if found || a.State != "confirmed" || a.ID != source.AddressID || a.LocalIP != source.LocalIP || a.PublicIP != source.PublicIP {
			return false
		}
		found = true
	}
	return found
}
