package awgports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
)

var ErrChanged = errors.New("AWG port authority or reservation changed")

// Read exposes only the lifecycle of the exact device's reservation.
func Read(ctx context.Context, tx pgx.Tx, device, id uuid.UUID) (Status, error) {
	row, err := sqlcgen.New(tx).ReadAWGPort(ctx, sqlcgen.ReadAWGPortParams{ID: id, DeviceID: device})
	if err != nil {
		return Status{}, fmt.Errorf("read AWG port: %w", err)
	}
	return Status{Version: row.Revision, Status: row.Phase}, nil
}

// Authority rechecks the full grant and the route against the current
// inventory after the database has locked their owners. Never use a caller
// supplied IP address to construct this proof.
type Authority func(context.Context, pgx.Tx, time.Time) (Proof, error)

func Reserve(ctx context.Context, tx pgx.Tx, r Request, link, pair uuid.UUID, authorize Authority) (Status, bool, error) {
	if !r.Valid() || authorize == nil || link == uuid.Nil || pair == uuid.Nil {
		return Status{}, false, ErrChanged
	}
	q := sqlcgen.New(tx)
	locked, err := q.LockAWGPortAuthority(ctx, sqlcgen.LockAWGPortAuthorityParams{LinkID: link, PairID: pair, DeviceID: r.DeviceID, GrantVersion: r.GrantVersion, DeliveryRevision: r.DeliveryRevision, RouteRevision: r.RouteRevision})
	if err != nil {
		return Status{}, false, fmt.Errorf("lock AWG port: %w", err)
	}
	now := time.Now().UTC()
	if !r.servicesFree(locked.Address, locked.Cores, locked.ChainStatus, locked.ChainExpected, now) {
		return Status{}, false, ErrChanged
	}
	busy, err := q.CheckAWGPortListeners(ctx, sqlcgen.CheckAWGPortListenersParams{NodeID: locked.ExitNodeID, Transport: r.Transport, FirstPort: r.First, LastPort: r.Last})
	if err != nil {
		return Status{}, false, fmt.Errorf("check AWG port: %w", err)
	}
	if busy {
		return Status{}, false, ErrChanged
	}
	proof, err := authorize(ctx, tx, now)
	if err != nil {
		return Status{}, false, fmt.Errorf("check AWG authority: %w", err)
	}
	if proof.LinkID != link || proof.PairID != pair || proof.PublicIP.String() != locked.PublicIp || proof.AddressID.String() != locked.CandidateID ||
		proof.ExitNodeID != locked.ExitNodeID || proof.LeaseID != locked.LeaseID || !proof.PeerIP.Is4() || !proof.PublicIP.Is4() || !proof.LocalIP.Is4() {
		return Status{}, false, ErrChanged
	}
	data, err := json.Marshal(struct {
		Request Request
		Proof   Proof
	}{r, proof})
	if err != nil {
		return Status{}, false, fmt.Errorf("encode AWG port: %w", err)
	}
	arg := sqlcgen.ReserveAWGPortParams{ID: r.ID, DeviceID: r.DeviceID, LeaseID: proof.LeaseID, ExitNodeID: proof.ExitNodeID, PublicAddr: proof.PublicIP.String(), LocalAddr: proof.LocalIP.String(), Transport: r.Transport, FirstPort: r.First, LastPort: r.Last, PeerFirst: r.PeerFirst, Proof: data}
	revision, err := q.ReserveAWGPort(ctx, arg)
	inserted := !errors.Is(err, pgx.ErrNoRows)
	if !inserted {
		revision, err = q.ReplayAWGPort(ctx, sqlcgen.ReplayAWGPortParams(arg))
	}
	if err != nil {
		return Status{}, false, fmt.Errorf("reserve AWG port: %w", err)
	}
	if !time.Now().Add(500 * time.Millisecond).Before(proof.RouteDeadline) {
		return Status{}, false, ErrChanged
	}
	return Status{Version: revision, Status: "reserved"}, inserted, nil
}

// Withdraw can release an unsent reservation in the same transaction. Once
// an application was attempted, only verified cleanup may release the range.
func Withdraw(ctx context.Context, tx pgx.Tx, device, id uuid.UUID, expected int64) (Status, error) {
	q := sqlcgen.New(tx)
	v, err := q.WithdrawAWGPort(ctx, sqlcgen.WithdrawAWGPortParams{ID: id, DeviceID: device, Expected: expected})
	if err != nil {
		return Status{}, fmt.Errorf("withdraw AWG port: %w", err)
	}
	if v != 2 {
		return Status{Version: v, Status: "withdrawing"}, nil
	}
	v, err = q.ReleaseUnsentAWGPort(ctx, sqlcgen.ReleaseUnsentAWGPortParams{ID: id, DeviceID: device})
	if err != nil {
		return Status{}, fmt.Errorf("release unsent AWG port: %w", err)
	}
	return Status{Version: v, Status: "released"}, nil
}
