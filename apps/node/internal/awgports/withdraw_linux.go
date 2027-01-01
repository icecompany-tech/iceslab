package awgports

import (
	"context"

	"github.com/google/uuid"
)

// WithdrawalSource is wired separately from the two observation endpoints.
// The panel authorizes one committed withdrawal; the controller and agent
// journals supply all kernel selectors. The request can never open a gate.
type WithdrawalSource struct{ Authority *ReceiptSource }

func (w WithdrawalSource) Withdraw(ctx context.Context, installation, reservation, generation uuid.UUID, version int64, scope, intent [32]byte) error {
	s := w.Authority
	if s == nil || version != 3 && version != 4 || generation != s.generation || scope == [32]byte{} || intent == [32]byte{} {
		return ErrInvalidPortCheck
	}
	return s.withLockedInstallation(ctx, installation, reservation, func(t CleanupTarget, list receiptList, current func() bool) error {
		if len(t.Reservations) != 1 || t.Reservations[0] != (ReservationRef{ID: reservation, Version: 2}) || t.Intent != intent {
			return ErrPortCheckUncertain
		}
		anchor := dnatAnchor{Scope: dnatScope{Installation: t.Installation, Node: t.Node, Generation: t.Generation, Boot: t.Boot, Namespace: t.Namespace, Reservations: t.Reservations}, Intent: t.Intent}
		l, err := lockDNAT(t.Directory)
		if err != nil {
			return err
		}
		rows, err := l.load(anchor)
		if l.Close() != nil || err != nil || len(rows) != 1 || rows[0].Proof.mappingDigest() != scope {
			return ErrPortCheckUncertain
		}
		row := rows[0]
		table := dnatTable(row.Proof)
		// Both operations reload this same immutable intent under their own
		// exclusive lock. Recheck directory identities immediately before send.
		apply := func(ctx context.Context, gen uint32, c dnatChange) error {
			if len(c.rows) != 1 || c.rows[0] != row || !current() {
				return ErrPortCheckUncertain
			}
			return applyDNATChange(ctx, gen, c)
		}
		inspect := func(ctx context.Context, p ExitObservation, id uuid.UUID) (dnatState, error) {
			if p != row.Proof || id != row.Instance {
				return dnatState{}, ErrPortCheckUncertain
			}
			raw, e := list(ctx, table)
			if e != nil {
				return dnatState{}, e
			}
			return parseDNATState(raw, p, id, false)
		}
		closed := func(ctx context.Context, name string, id uuid.UUID) (closedDNAT, error) {
			if name != table || id != row.Instance {
				return closedDNAT{}, ErrPortCheckUncertain
			}
			raw, e := list(ctx, table)
			if e != nil {
				return closedDNAT{}, e
			}
			if stamp, e := readCleanupTable(raw, table, id); e == nil {
				return stamp, nil
			}
			state, e := parseDNATState(raw, row.Proof, id, false)
			if e != nil || state != (dnatState{Identity: row.Kernel, Activated: true, Withdrawn: true}) {
				return closedDNAT{}, ErrPortCheckUncertain
			}
			return closedDNAT{instance: id, table: state.Identity.Table, gate: state.Identity.Gate}, nil
		}
		// An interrupted drain may have committed. Never recreate a withdrawal
		// marker on a retired table. finish validates the local ticket and handles.
		raw, err := list(ctx, table)
		if err != nil {
			return err
		}
		if _, err = readCleanupTable(raw, table, row.Instance); err != nil {
			if err = recoverDNAT(ctx, t.Directory, anchor, inspect, readDNATGeneration, apply); err != nil {
				return err
			}
			// A surviving installer still owns its binds. Release only after
			// recoverDNAT positively identified this exact withdrawn marker.
			// Cleanup must then bind the entire range again; any intervening
			// conflicting holder leaves the range reserved.
			if value, ok := s.claims.Load(row.Instance); ok {
				live := value.(*installedClaim)
				if live.installation != installation || live.digest != intent || live.row != row ||
					live.holder.instance != row.Instance || live.holder.proof != row.Proof || !current() {
					return ErrPortCheckUncertain
				}
				if live.holder.release() != nil {
					return ErrPortCheckUncertain
				}
				s.claims.CompareAndDelete(row.Instance, live)
			}
		}
		driver := dnatCleanup{generation: readDNATGeneration, inspect: inspect, closed: closed, apply: apply}
		// Outstanding tuples leave the gate closed. A subsequent scheduled pass
		// has to prove the whole journal and current kernel state again.
		return driver.finish(ctx, t.Directory, anchor, nil)
	})
}
