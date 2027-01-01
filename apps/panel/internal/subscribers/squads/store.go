// Package squads reads squad settings, membership counts and subscription grants.
package squads

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads/sqlcgen"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// NewDBStore wraps the pool.
func NewDBStore(pool *pgxpool.Pool) *DBStore { return &DBStore{queries: sqlcgen.New(pool)} }

func noSquadRow(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// MembershipQueue stores a reconciliation alongside the grant change.
type MembershipQueue interface {
	EnqueueMembership(context.Context, pgx.Tx, uuid.UUID) error
}

type Writer struct {
	pool  *pgxpool.Pool
	queue MembershipQueue
}

func NewWriter(pool *pgxpool.Pool, queue MembershipQueue) *Writer {
	return &Writer{pool: pool, queue: queue}
}

func (w *Writer) reorder(ctx context.Context, expected, desired []uuid.UUID) ([]uuid.UUID, error) {
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := q.LockSquadOrder(ctx); err != nil {
			return fmt.Errorf("lock squad order: %w", err)
		}
		actual, err := q.SquadOrder(ctx)
		if err != nil {
			return fmt.Errorf("read squad order: %w", err)
		}
		if slices.Equal(actual, desired) {
			return nil
		}
		if !slices.Equal(expected, actual) {
			r := kernel.Refuse("SQUAD_ORDER_CONFLICT", "Squad order changed. Reload it before trying again.")
			r.Fields = map[string]any{"ids": append([]uuid.UUID{}, actual...)}
			return fmt.Errorf("squad order: %w", r)
		}
		if err := q.SaveSquadOrder(ctx, desired); err != nil {
			return fmt.Errorf("save squad order: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reorder squads: %w", err)
	}
	return desired, nil
}

var errMembersChanged = errors.New("squad membership changed while acquiring locks")

// lockEditedMembers takes the same per-user locks as the Go membership writer
// and worker in UUID order, then locks the referenced catalog rows before the squad.
// This matches the deletion order even when saving the same selection again.
// A concurrent addition before the squad lock requires a fresh transaction.
func lockEditedMembers(ctx context.Context, tx pgx.Tx, q *sqlcgen.Queries, id uuid.UUID, in writeInput) ([]sqlcgen.SquadMembersForEditRow, error) {
	members, err := q.SquadMembersForEdit(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read edited members: %w", err)
	}
	for _, m := range members {
		if err := contract.LockMembership(ctx, tx, m.UserID); err != nil {
			return nil, fmt.Errorf("lock edited member: %w", err)
		}
	}
	if len(in.Profiles) > 0 {
		if err := q.LockGrantProfiles(ctx, in.Profiles); err != nil {
			return nil, fmt.Errorf("lock grant profiles: %w", err)
		}
	}
	if len(in.Hosts) > 0 {
		if err := q.LockGrantHosts(ctx, in.Hosts); err != nil {
			return nil, fmt.Errorf("lock grant hosts: %w", err)
		}
	}
	if _, err := q.LockEditedSquad(ctx, id); err != nil {
		if noSquadRow(err) {
			return nil, notFound(id)
		}
		return nil, fmt.Errorf("lock edited squad: %w", err)
	}
	current, err := q.SquadMembersForEdit(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("confirm edited members: %w", err)
	}
	if !slices.Equal(members, current) {
		return nil, errMembersChanged
	}
	return current, nil
}

func (w *Writer) mutate(ctx context.Context, id uuid.UUID, in writeInput, create, remove bool) (Squad, error) {
	if !create && id == uuid.MustParse(allSquadID) {
		return Squad{}, protectedSquad()
	}
	var result Squad
	for {
		err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			q := sqlcgen.New(tx)
			var members []sqlcgen.SquadMembersForEditRow
			if create {
				if err := q.LockSquadOrder(ctx); err != nil {
					return fmt.Errorf("lock squad inserts: %w", err)
				}
			} else {
				var err error
				members, err = lockEditedMembers(ctx, tx, q, id, in)
				if err != nil {
					return err
				}
			}
			if remove {
				ids := make([]uuid.UUID, 0, len(members))
				for _, m := range members {
					ids = append(ids, m.UserID)
				}
				if err := q.RemoveSquad(ctx, id); err != nil {
					return fmt.Errorf("delete squad: %w", err)
				}
				if err := q.RestoreOrphanMemberships(ctx, sqlcgen.RestoreOrphanMembershipsParams{AllSquad: uuid.MustParse(allSquadID), Users: ids}); err != nil {
					return fmt.Errorf("restore orphaned squad members: %w", err)
				}
			} else {
				if err := saveSquad(ctx, tx, q, id, in, create); err != nil {
					return err
				}
				var err error
				result, err = New(&DBStore{queries: q}, topology.NewReader(tx)).Get(ctx, id)
				if err != nil {
					return fmt.Errorf("read saved squad: %w", err)
				}
			}
			for _, m := range members {
				if !m.Active {
					continue
				}
				if w.queue == nil {
					return errors.New("squad reconciliation unavailable")
				}
				if err := w.queue.EnqueueMembership(ctx, tx, m.UserID); err != nil {
					return fmt.Errorf("enqueue squad member: %w", err)
				}
			}
			return nil
		})
		if errors.Is(err, errMembersChanged) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return Squad{}, classifyEdit(err, in, create)
		}
		return result, nil
	}
}

func classifyEdit(err error, in writeInput, create bool) error {
	var p *pgconn.PgError
	if errors.As(err, &p) {
		if p.Code == "23505" && p.ConstraintName == "groups_name_key" && in.Name != nil {
			return nameTaken(*in.Name)
		}
		if p.Code == "23503" {
			if p.ConstraintName == "groups_custom_routing_preset_id_fkey" && in.CustomPreset.Value != nil {
				return missingPreset(*in.CustomPreset.Value)
			}
			// Prisma's nested connects on create fail as a missing target.
			if create && (strings.HasPrefix(p.ConstraintName, "group_cascade") || strings.HasPrefix(p.ConstraintName, "group_route_policies")) {
				return errors.New("squad relation missing")
			}
			return &kernel.Refusal{Code: "REFERENCED", Message: "This record is still used by another one, remove that use first"}
		}
	}
	return fmt.Errorf("save squad: %w", err)
}

// A missing group_hosts row set means every host of each granted profile.
// The squad row is already locked. Read the latest assignments only after
// acquiring that lock so concurrent edits and catalog removals serialize.
func checkHostSelection(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, in writeInput) error {
	if in.Hosts == nil || len(in.Hosts) > 0 || (in.Profiles != nil && len(in.Profiles) == 0) {
		return nil
	}
	hosts, err := q.Hosts(ctx, []uuid.UUID{id})
	if err != nil {
		return fmt.Errorf("read current host selection: %w", err)
	}
	if len(hosts) == 0 {
		return nil
	}
	if in.Profiles == nil {
		profiles, err := q.Profiles(ctx, []uuid.UUID{id})
		if err != nil {
			return fmt.Errorf("read current profile grants: %w", err)
		}
		if len(profiles) == 0 {
			return nil
		}
	}
	r := kernel.Refuse("HOST_SELECTION_REQUIRED", "Select the remaining hosts or clear both host and profile grants together.")
	r.Fields = map[string]any{"squadIds": []uuid.UUID{id}}
	return fmt.Errorf("refuse implicit broad squad access: %w", r)
}

func saveSquad(ctx context.Context, tx pgx.Tx, q *sqlcgen.Queries, id uuid.UUID, in writeInput, create bool) error {
	if !create {
		if err := checkHostSelection(ctx, q, id, in); err != nil {
			return err
		}
	}
	if in.Name != nil {
		taken, err := q.SquadNameTaken(ctx, sqlcgen.SquadNameTakenParams{Name: *in.Name, ExceptID: id})
		if err != nil {
			return fmt.Errorf("check squad name: %w", err)
		}
		if taken {
			return nameTaken(*in.Name)
		}
	}
	rows, off, err := wantedExits(ctx, topology.NewReader(tx), in.ACL)
	if err != nil {
		return err
	}
	if custom := in.CustomPreset.Value; custom != nil {
		names, err := routing.NewPresets(tx).Names(ctx, []uuid.UUID{*custom})
		if err != nil {
			return fmt.Errorf("check routing preset: %w", err)
		}
		if _, ok := names[*custom]; !ok {
			return missingPreset(*custom)
		}
	}
	if in.HWIDOverflow {
		return errors.New("squad device limit out of range")
	}
	if create {
		if in.Name == nil {
			return errors.New("squad name missing")
		}
		err = q.AddSquad(ctx, sqlcgen.AddSquadParams{ID: id, Name: *in.Name, Description: in.Description.Value,
			RoutingPreset: in.RoutingPreset.Value, CustomRoutingPresetID: in.CustomPreset.Value, HwidDeviceLimit: in.HWID.Value})
	} else if in.Name != nil || in.Description.Set || in.RoutingPreset.Set || in.CustomPreset.Set || in.HWID.Set ||
		in.Hosts != nil || in.Profiles != nil || in.ACL != nil {
		// A first host restriction can be an insert with no previous child
		// to lock. Touch the squad for grant edits too, so a reservation
		// locking this row cannot authorize from an older snapshot.
		err = q.EditSquad(ctx, sqlcgen.EditSquadParams{ID: id, Name: in.Name, SetDescription: in.Description.Set, Description: in.Description.Value,
			SetRoutingPreset: in.RoutingPreset.Set || in.CustomPreset.Value != nil, RoutingPreset: in.RoutingPreset.Value,
			SetCustomPreset: in.CustomPreset.Set || in.RoutingPreset.Value != nil, CustomRoutingPresetID: in.CustomPreset.Value,
			SetHwid: in.HWID.Set, HwidDeviceLimit: in.HWID.Value})
	}
	if err != nil {
		return fmt.Errorf("write squad fields: %w", err)
	}
	return replaceGrants(ctx, q, id, in, rows, off)
}

func replaceGrants(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, in writeInput, rows []ExitRow, off []uuid.UUID) error {
	if in.Profiles != nil {
		if err := q.ClearSquadProfiles(ctx, id); err != nil {
			return fmt.Errorf("clear squad profiles: %w", err)
		}
		if err := q.SetSquadProfiles(ctx, sqlcgen.SetSquadProfilesParams{SquadID: id, Ids: in.Profiles}); err != nil {
			return fmt.Errorf("set squad profiles: %w", err)
		}
	}
	if in.Hosts != nil {
		if err := q.ClearSquadHosts(ctx, id); err != nil {
			return fmt.Errorf("clear squad hosts: %w", err)
		}
		if err := q.SetSquadHosts(ctx, sqlcgen.SetSquadHostsParams{SquadID: id, Ids: in.Hosts}); err != nil {
			return fmt.Errorf("set squad hosts: %w", err)
		}
	}
	if in.ACL != nil {
		if err := q.ClearSquadExits(ctx, id); err != nil {
			return fmt.Errorf("clear squad exits: %w", err)
		}
		if err := q.ClearSquadOff(ctx, id); err != nil {
			return fmt.Errorf("clear disabled cascades: %w", err)
		}
		for _, row := range rows {
			if err := q.InsertSquadExit(ctx, sqlcgen.InsertSquadExitParams{GroupID: id, CascadeID: row.CascadeID, DirectionID: row.DirectionID, ExitNodeID: row.ExitNodeID}); err != nil {
				return fmt.Errorf("insert squad exit: %w", err)
			}
		}
		if err := q.SetSquadOff(ctx, sqlcgen.SetSquadOffParams{SquadID: id, Ids: off}); err != nil {
			return fmt.Errorf("set disabled cascades: %w", err)
		}
	}
	if in.Policies != nil {
		if err := q.ClearSquadPolicies(ctx, id); err != nil {
			return fmt.Errorf("clear squad policies: %w", err)
		}
		if err := q.SetSquadPolicies(ctx, sqlcgen.SetSquadPoliciesParams{SquadID: id, Ids: in.Policies}); err != nil {
			return fmt.Errorf("set squad policies: %w", err)
		}
	}
	return nil
}

// Reader reads squad settings and grants for the subscription snapshot.
type Reader struct {
	q *sqlcgen.Queries
}

// NewReader reads through db, a pool or a transaction.
func NewReader(db sqlcgen.DBTX) *Reader {
	return &Reader{q: sqlcgen.New(db)}
}

// SnapshotSquads is every squad, ordered by id.
func (r *Reader) SnapshotSquads(ctx context.Context) ([]contract.SquadRecord, error) {
	return r.snapshotSquads(ctx, nil)
}

// UserSnapshotSquads projects just this user's memberships and their ACLs.
func (r *Reader) UserSnapshotSquads(ctx context.Context, id uuid.UUID) ([]contract.SquadRecord, error) {
	return r.snapshotSquads(ctx, &id)
}

func (r *Reader) snapshotSquads(ctx context.Context, id *uuid.UUID) ([]contract.SquadRecord, error) {
	rows, err := r.q.AllSquads(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("squads: %w", err)
	}
	out := make([]contract.SquadRecord, 0, len(rows))
	for _, row := range rows {
		var presetID *string
		if row.CustomRoutingPresetID != nil {
			presetID = new(row.CustomRoutingPresetID.String())
		}
		out = append(out, contract.SquadRecord{
			ID:                    row.ID.String(),
			Name:                  row.Name,
			HwidDeviceLimit:       row.HwidDeviceLimit,
			RoutingPreset:         row.RoutingPreset,
			CustomRoutingPresetID: presetID,
			HostGrant:             &contract.SquadHostGrant{ProfileIDs: row.ProfileIds, HostIDs: row.HostIds},
		})
	}
	return out, nil
}
