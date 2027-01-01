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

// ConfirmAWGPortActivation is a single attempt for an already pinned
// installation. It never sends an ARM command. Ambiguity retains the slots.
// Callers must withdraw on failure or read back an uncertain commit.
func ConfirmAWGPortActivation(ctx context.Context, pool *pgxpool.Pool, device, id uuid.UUID, probe awgports.Observer) (awgports.Status, error) {
	if pool == nil || probe == nil || device == uuid.Nil || id == uuid.Nil {
		return awgports.Status{}, awgports.ErrChanged
	}
	var pending awgports.Application
	var seen awgports.Observation
	var verify fleet.LeaseTargetCheck
	check := func(tx pgx.Tx) error {
		ok, err := productaccess.TryLock(ctx, tx)
		if err != nil {
			return fmt.Errorf("lock AWG product changes: %w", err)
		}
		if !ok {
			return awgports.ErrChanged
		}
		current, err := awgports.ReadApplication(ctx, tx, device, id)
		if err != nil {
			return fmt.Errorf("read AWG port application: %w", err)
		}
		if verify != nil && current != pending {
			return awgports.ErrChanged
		}
		r := current.Request
		ref, err := lockDevicePortAccess(ctx, tx, r)
		if err != nil {
			return fmt.Errorf("lock AWG device access: %w", err)
		}
		link, err := peerLink(ref.Identity)
		if err != nil || link != current.Proof.LinkID {
			return awgports.ErrChanged
		}
		authorize := func(ctx context.Context, tx pgx.Tx, now time.Time) (awgports.Proof, error) {
			return authorizeAWGPorts(ctx, tx, link, ref, r, now)
		}
		if verify == nil {
			pending = current
			return current.CheckAuthority(ctx, tx, authorize)
		}
		if err = verify(ctx, fleet.NewNodes(tx)); err != nil {
			return fmt.Errorf("verify AWG port permit: %w", err)
		}
		if e := current.Confirm(ctx, tx, seen, authorize); e != nil {
			return fmt.Errorf("confirm AWG port activation: %w", e)
		}
		// The update is still invisible. Require a second, independent
		// kernel read after acquiring the row and authority locks. Bound
		// this one read tightly. Never acquire another pool connection.
		return recheckAWGPortPermit(ctx, tx, current)
	}
	opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	if err := pgx.BeginTxFunc(ctx, pool, opts, check); err != nil {
		return awgports.Status{}, fmt.Errorf("begin AWG port activation: %w", err)
	}
	// No database locks during the external exchange or initial exit readback.
	deadline := minPortDeadline(pending.Proof.RouteDeadline.Add(-500*time.Millisecond), time.Now().Add(5*time.Second))
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var err error
	seen, err = pending.Observe(ctx, probe)
	if err != nil {
		return awgports.Status{}, fmt.Errorf("observe AWG port activation: %w", err)
	}
	t := fleet.NewUserTransport(fleet.NewNodes(pool))
	verify, err = t.CheckPortPermit(ctx, pending.Proof.ExitNodeID, pending.Generation, pending.Installation, id, pending.CleanupScope(), pending.Intent, pending.Leaf)
	if err != nil {
		return awgports.Status{}, fmt.Errorf("verify AWG port permit: %w", err)
	}
	if verify == nil {
		return awgports.Status{}, awgports.ErrChanged
	}
	if err = pgx.BeginTxFunc(ctx, pool, opts, check); err != nil {
		return awgports.Status{}, fmt.Errorf("commit AWG port activation: %w", err)
	}
	return awgports.Status{Status: "active", Version: 3}, nil
}

// Bound all final reads together. Use the existing transaction for the
// trust snapshot and a separate nonce for each authorization.
func recheckAWGPortPermit(ctx context.Context, tx pgx.Tx, apps ...awgports.Application) error {
	if len(apps) == 0 {
		return awgports.ErrChanged
	}
	final, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	nodes := fleet.NewNodes(tx)
	transport := fleet.NewUserTransport(nodes)
	defer transport.CloseIdleConnections()
	for _, current := range apps {
		recheck, e := transport.CheckPortPermit(final, current.Proof.ExitNodeID, current.Generation, current.Installation, current.Request.ID, current.CleanupScope(), current.Intent, current.Leaf)
		if e != nil {
			return fmt.Errorf("recheck AWG port permit: %w", e)
		}
		if recheck == nil {
			return awgports.ErrChanged
		}
		if e = recheck(final, nodes); e != nil {
			return fmt.Errorf("recheck AWG port authority: %w", e)
		}
	}
	if err := final.Err(); err != nil {
		return fmt.Errorf("recheck AWG port deadline: %w", err)
	}
	return nil
}

func minPortDeadline(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
