package nativegre

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestReadActiveAWGRoute(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*activeAWGRouteTx, *time.Time)
		want   error
	}{
		{name: "exact"},
		{"no_journal", func(x *activeAWGRouteTx, _ *time.Time) { x.journalErr = pgx.ErrNoRows }, wire.ErrNativeGREUnready},
		{"applying", func(x *activeAWGRouteTx, _ *time.Time) { x.row.Status = string(Applying) }, wire.ErrNativeGREUnready},
		{"exit_revoked", func(x *activeAWGRouteTx, _ *time.Time) { x.row.ExitRevoked = true }, wire.ErrNativeGREUnready},
		{"wrong_link", func(x *activeAWGRouteTx, _ *time.Time) { x.row.LinkID = uuid.Nil }, ErrStaleRevision},
		{"wrong_revision", func(x *activeAWGRouteTx, _ *time.Time) { x.row.Revision++ }, ErrStaleRevision},
		{"wrong_digest", func(x *activeAWGRouteTx, _ *time.Time) { x.row.PlanSha256 = "bad" }, ErrStaleRevision},
		{"wrong_journal_deadline", func(x *activeAWGRouteTx, _ *time.Time) { x.row.ValidUntil = x.row.ValidUntil.Add(time.Second) }, ErrStaleRevision},
		{"wrong_entry_probe", func(x *activeAWGRouteTx, _ *time.Time) { x.row.EntryProbe = []byte("null") }, wire.ErrNativeGREUnready},
		{"wrong_exit_probe", func(x *activeAWGRouteTx, _ *time.Time) { x.row.ExitProbe = x.row.EntryProbe }, wire.ErrNativeGREUnready},
		{"insufficient_kernel_budget", func(x *activeAWGRouteTx, now *time.Time) {
			*now = x.row.ValidUntil.Truncate(time.Second).Add(-500 * time.Millisecond)
		}, wire.ErrNativeGREUnready},
		{"no_binding", func(x *activeAWGRouteTx, _ *time.Time) { x.bindingErr = pgx.ErrNoRows }, wire.ErrNativeGREUnready},
		{"wrong_binding_revision", func(x *activeAWGRouteTx, _ *time.Time) { x.binding.Revision++ }, ErrStaleRevision},
		{"invalid_binding", func(x *activeAWGRouteTx, _ *time.Time) { x.binding.Proof = []byte("{}") }, ErrStaleRevision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.plan.ValidUntil = f.plan.ValidUntil.Add(-120 * time.Millisecond)
			record := postgresRecord(t, f.plan)
			binding := AWGBinding{
				Revision: record.Plan.Revision, OwnerID: uuid.UUID{15: 21}, DeviceID: uuid.UUID{15: 22},
				ProfileID: uuid.UUID{15: 23}, BindingID: uuid.UUID{15: 24}, ProductID: uuid.UUID{15: 25}, LeaseID: uuid.UUID{15: 26},
				DeviceRevision: 1, DeliveryRevision: 2, GrantVersion: 3, PairVersion: 4, LeaseVersion: 5,
			}
			tx := &activeAWGRouteTx{t: t, link: record.Plan.LinkID,
				row: sqlcgen.PanelNativeGreJournal{
					LinkID: record.Plan.LinkID, Revision: 1, PlanSha256: record.PlanSHA256,
					Plan: marshalPortTest(t, record.Plan), Status: string(Active), ValidUntil: record.Plan.ValidUntil,
					EntryProbe: marshalPortTest(t, f.transport.probe(record.fence(Entry))),
					ExitProbe:  marshalPortTest(t, f.transport.probe(record.fence(Exit))),
				},
				binding: sqlcgen.ReadNativeGREAWGRow{Revision: 1, Proof: marshalPortTest(t, binding)},
			}
			now := f.now
			if tc.change != nil {
				tc.change(tx, &now)
			}
			plan, proof, err := ReadActiveAWGRoute(t.Context(), tx, tx.link, now)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want == nil {
				if !reflect.DeepEqual(plan, f.plan) || proof != binding || tx.reads != 2 {
					t.Fatal("route and binding were not loaded intact in the same transaction")
				}
			} else if !reflect.DeepEqual(plan, wire.NativeGREPlan{}) || proof != (AWGBinding{}) {
				t.Fatal("failed read returned partial authority")
			}
		})
	}
}

func marshalPortTest(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type activeAWGRouteTx struct {
	pgx.Tx
	t                      *testing.T
	link                   uuid.UUID
	row                    sqlcgen.PanelNativeGreJournal
	binding                sqlcgen.ReadNativeGREAWGRow
	journalErr, bindingErr error
	reads                  int
}

func (x *activeAWGRouteTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	x.t.Helper()
	if len(args) != 1 || args[0] != x.link {
		x.t.Fatalf("read used a different link: %v", args)
	}
	x.reads++
	switch {
	case x.reads == 1 && strings.HasPrefix(query, "-- name: ReadNativeGRERecord "):
		r := x.row
		return activeAWGRouteRow{x.journalErr, []any{
			r.LinkID, r.Revision, r.PlanSha256, r.Plan, r.ValidUntil, r.Status, r.EntryProbe, r.ExitProbe, r.EntryRevoked, r.ExitRevoked,
		}}
	case x.reads == 2 && strings.HasPrefix(query, "-- name: ReadNativeGREAWG "):
		return activeAWGRouteRow{x.bindingErr, []any{x.binding.Revision, x.binding.Proof}}
	default:
		x.t.Fatalf("unexpected database read %q", query)
		return nil
	}
}

type activeAWGRouteRow struct {
	err    error
	values []any
}

func (r activeAWGRouteRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return errors.New("unexpected sqlc scan shape")
	}
	for i, d := range dest {
		reflect.ValueOf(d).Elem().Set(reflect.ValueOf(r.values[i]))
	}
	return nil
}
