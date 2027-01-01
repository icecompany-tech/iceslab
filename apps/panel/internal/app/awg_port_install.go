package app

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PreparedPort struct {
	publication  awgports.Publication
	intent, leaf [32]byte
	verify       fleet.LeaseTargetCheck
}

func (a PreparedPort) Intent() [32]byte { return a.intent }

func portCommand(p awgports.Publication) fleet.PortInstallCommand {
	r, b := p.Request, p.Proof
	return fleet.PortInstallCommand{Node: b.ExitNodeID, Generation: p.Generation, Installation: p.Installation, Reservation: r.ID, Version: 2,
		Device: r.DeviceID, Lease: b.LeaseID, LeaseVersion: b.LeaseVersion, Local: b.LocalIP, Peer: b.PeerIP, Transport: r.Transport, First: uint16(r.First),
		Last: uint16(r.Last), PeerFirst: uint16(r.PeerFirst), Link: b.LinkID, Attempt: r.AttemptID, Revision: uint64(r.RouteRevision),
		Plan: p.RouteDigest, Until: b.RouteDeadline.Unix(), Scope: fmt.Sprintf("%x", p.CleanupScope())}
}

// Reauthorize against the committed application, including the exact route,
// device, assignment, address inventory and exit certificate generation.
func lockPortInstall(ctx context.Context, tx pgx.Tx, p awgports.Publication, intent [32]byte) ([32]byte, error) {
	var zero [32]byte
	if ok, e := productaccess.TryLock(ctx, tx); e != nil || !ok {
		return zero, awgports.ErrChanged
	}
	ref, e := lockDevicePortAccess(ctx, tx, p.Request)
	if e != nil {
		return zero, e
	}
	link, e := peerLink(ref.Identity)
	if e != nil || link != p.Proof.LinkID {
		return zero, awgports.ErrChanged
	}
	current := awgports.Application{Publication: p}
	if e = current.CheckAuthority(ctx, tx, func(ctx context.Context, tx pgx.Tx, now time.Time) (awgports.Proof, error) {
		return authorizeAWGPorts(ctx, tx, link, ref, p.Request, now)
	}); e != nil {
		return zero, fmt.Errorf("check AWG port authority: %w", e)
	}
	leaf, e := p.LockDispatch(ctx, tx, intent)
	if e != nil {
		return zero, fmt.Errorf("lock AWG port dispatch: %w", e)
	}
	return leaf, nil
}

// PrepareAWGPortInstall contacts the exit only after the dispatch committed.
// No sockets are exposed by this step. Abandon uncertain requests and withdraw.
func PrepareAWGPortInstall(ctx context.Context, pool *pgxpool.Pool, p awgports.Publication) (PreparedPort, error) {
	var result PreparedPort
	if pool == nil || !p.Request.Valid() {
		return result, awgports.ErrChanged
	}
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var e error
		result.leaf, e = lockPortInstall(ctx, tx, p, [32]byte{})
		return e
	})
	if err != nil {
		return PreparedPort{}, fmt.Errorf("prepare AWG port install transaction: %w", err)
	}
	t := fleet.NewUserTransport(fleet.NewNodes(pool))
	defer t.CloseIdleConnections()
	result.intent, result.verify, err = t.InstallPort(ctx, portCommand(p), result.leaf)
	if err != nil || result.verify == nil {
		return PreparedPort{}, awgports.ErrChanged
	}
	result.publication = p
	return result, nil
}

// Keep the monotonic component of start across all three transactions.
// Sending the UTC millisecond bound alone would restart the local budget
// after a backwards clock adjustment.
type portArmWindow struct {
	beforeMS int64
	end      time.Time
}

func newPortArmWindow(start time.Time, until int64) portArmWindow {
	ms := min(start.Add(time.Second).UnixMilli(), time.Unix(until, 0).UnixMilli())
	return portArmWindow{beforeMS: ms, end: start.Add(time.UnixMilli(ms).Sub(start))}
}

func (w portArmWindow) live(now time.Time) bool {
	return now.Before(w.end) && now.UnixMilli() < w.beforeMS
}

// ARM only stages a closed installation. A failed or ambiguous COMMIT
// cannot dispatch the opening command. Reauthorize under the writer locks
// again after commit, without extending the original submission deadline.
func (a PreparedPort) Arm(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := a.arm(ctx, pool)
	return err
}

// The first result records a possible OPEN even if its reply or the
// transaction result is lost. Earlier stages can only install closed rules.
func (a PreparedPort) arm(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	if pool == nil || a.verify == nil || a.intent == [32]byte{} {
		return false, awgports.ErrChanged
	}
	p := a.publication
	opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	check := func(ctx context.Context, tx pgx.Tx, intent [32]byte) error {
		leaf, err := lockPortInstall(ctx, tx, p, intent)
		if err != nil || leaf != a.leaf {
			return awgports.ErrChanged
		}
		return a.verify(ctx, fleet.NewNodes(tx))
	}
	if err := pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
		if err := check(ctx, tx, [32]byte{}); err != nil {
			return err
		}
		return awgports.PinIntent(ctx, tx, p, a.intent)
	}); err != nil {
		return false, fmt.Errorf("pin AWG port install intent: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var nonce uuid.UUID
	var window portArmWindow
	command := portCommand(p)
	command.Intent = fmt.Sprintf("%x", a.intent)
	if err := pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
		if err := check(ctx, tx, a.intent); err != nil {
			return err
		}
		nodes := fleet.NewNodes(tx)
		t := fleet.NewUserTransport(nodes)
		defer t.CloseIdleConnections()
		window = newPortArmWindow(time.Now(), command.Until)
		command.ArmBeforeMS = window.beforeMS
		send, stop := context.WithDeadline(ctx, window.end)
		defer stop()
		staged, verify, err := t.StagePort(send, command, a.leaf)
		if err != nil || staged == uuid.Nil || verify == nil {
			return awgports.ErrChanged
		}
		nonce = staged
		return verify(ctx, nodes)
	}); err != nil {
		return false, fmt.Errorf("stage AWG port install: %w", err)
	}
	command.CommitOf = nonce
	// The exit has verified the issuer six times by the time this call
	// returns. It still has no permission to forward. Never send OPEN on
	// a failed transaction, including loss of its PostgreSQL commit reply.
	var confirmation uuid.UUID
	if err := pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
		if err := check(ctx, tx, a.intent); err != nil {
			return err
		}
		nodes := fleet.NewNodes(tx)
		t := fleet.NewUserTransport(nodes)
		defer t.CloseIdleConnections()
		if !window.live(time.Now()) {
			return awgports.ErrChanged
		}
		send, stop := context.WithDeadline(ctx, window.end)
		defer stop()
		id, verify, err := t.StagePort(send, command, a.leaf)
		if err != nil || id == uuid.Nil || verify == nil {
			return awgports.ErrChanged
		}
		confirmation = id
		return verify(ctx, nodes)
	}); err != nil {
		return false, fmt.Errorf("confirm AWG port install: %w", err)
	}
	command.OpenOf = confirmation
	attempted := false
	err := pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
		if err := check(ctx, tx, a.intent); err != nil {
			return err
		}
		if !window.live(time.Now()) {
			return awgports.ErrChanged
		}
		nodes := fleet.NewNodes(tx)
		t := fleet.NewUserTransport(nodes)
		defer t.CloseIdleConnections()
		// Hold the lock through the deadline on an uncertain open.
		send, stop := context.WithDeadline(ctx, window.end)
		defer stop()
		attempted = true
		hash, verify, err := t.InstallPort(send, command, a.leaf)
		if err != nil || hash != a.intent || verify == nil || !window.live(time.Now()) {
			hold := max(time.Until(window.end), time.Until(time.UnixMilli(window.beforeMS)))
			if left := hold + 250*time.Millisecond; left > 0 {
				<-time.After(left)
			}
			return awgports.ErrChanged
		}
		return verify(ctx, nodes)
	})
	if err != nil {
		return attempted, fmt.Errorf("install AWG port: %w", err)
	}
	return attempted, nil
}
