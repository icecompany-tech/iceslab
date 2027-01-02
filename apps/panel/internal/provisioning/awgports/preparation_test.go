package awgports

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestAWGPortPreparation(t *testing.T) {
	r := Request{ID: uuid.New(), DeviceID: uuid.New(), AttemptID: uuid.New(),
		GrantVersion: 2, DeviceRevision: 3, DeliveryRevision: 4, RouteRevision: 5,
		Transport: "tcp", First: 24011, Last: 24013, PeerFirst: 24020}
	p := Proof{
		LinkID: uuid.New(), PairID: uuid.New(), OwnerID: uuid.New(), ProfileID: uuid.New(),
		BindingID: uuid.New(), EntryNodeID: uuid.New(), ExitNodeID: uuid.New(), ProductID: uuid.New(),
		LeaseID: uuid.New(), AddressID: uuid.New(), LeaseVersion: 2, PairVersion: 3,
		LocalIP: netip.MustParseAddr("192.0.2.10"), PublicIP: netip.MustParseAddr("198.51.100.10"),
		PeerIP: netip.MustParseAddr("10.66.66.10"), RouteDeadline: time.Now().UTC().Truncate(time.Second).Add(20 * time.Second),
	}
	refused := errors.New("recheck refused")
	for _, tc := range []struct {
		name                                               string
		discoveryErr, replayErr, authorityErr              error
		listenerBusy, changedProof, expired, wrongIdentity bool
		wantCalls                                          int
		wantErr                                            error
	}{
		{name: "exact reservation", wantCalls: 4},
		{name: "missing or wrong revision", discoveryErr: pgx.ErrNoRows, wantCalls: 1, wantErr: ErrChanged},
		{name: "wrong identity inside proof", wrongIdentity: true, wantCalls: 1, wantErr: ErrChanged},
		{name: "listener conflict", listenerBusy: true, wantCalls: 3, wantErr: ErrChanged},
		{name: "rights or route lost", authorityErr: refused, wantCalls: 3, wantErr: refused},
		{name: "peer IP changed", changedProof: true, wantCalls: 3, wantErr: ErrChanged},
		{name: "row no longer matches", replayErr: pgx.ErrNoRows, wantCalls: 4, wantErr: ErrChanged},
		{name: "no time for preparation", expired: true, wantCalls: 3, wantErr: ErrChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := p
			if tc.expired {
				current.RouteDeadline = time.Now().UTC().Add(200 * time.Millisecond)
			}
			stored := r
			if tc.wrongIdentity {
				stored.DeviceID = uuid.New()
			}
			raw, err := json.Marshal(struct {
				Request Request
				Proof   Proof
			}{stored, current})
			if err != nil {
				t.Fatal(err)
			}
			cores, err := json.Marshal(map[string]any{
				"observedAt": time.Now().UTC(),
				"cores":      []map[string]any{{"name": "xray", "reservedPorts": []any{}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			fake := &preparationTx{t: t, calls: []preparationCall{
				{"ReadAWGPortPreparation", []any{r.ID, r.DeviceID, int64(1)}, []any{raw}, tc.discoveryErr},
				{"LockAWGPortAuthority", []any{p.LinkID, p.PairID, r.DeviceID, r.GrantVersion, r.DeliveryRevision, r.RouteRevision},
					[]any{p.ExitNodeID, p.LeaseID, "192.0.2.10:443", cores, []byte(nil), false, p.PublicIP.String(), p.AddressID.String()}, nil},
				{"CheckAWGPortListeners", []any{p.ExitNodeID, r.Transport, r.First, r.Last}, []any{tc.listenerBusy}, nil},
				{"ReplayAWGPort", []any{r.ID, r.DeviceID, p.LeaseID, p.ExitNodeID, p.PublicIP.String(), p.LocalIP.String(),
					r.Transport, r.First, r.Last, r.PeerFirst, raw}, []any{int64(1)}, tc.replayErr},
			}}
			gotR, gotP, err := ReadPreparation(t.Context(), fake, r.DeviceID, r.ID, 1)
			if err == nil {
				err = CheckPreparation(t.Context(), fake, gotR, gotP, 1,
					func(_ context.Context, tx pgx.Tx, now time.Time) (Proof, error) {
						if tx != fake || now.IsZero() {
							t.Fatal("authority was not checked in the caller transaction")
						}
						if tc.changedProof {
							current.PeerIP = netip.MustParseAddr("10.66.66.11")
						}
						return current, tc.authorityErr
					})
			}
			if !errors.Is(err, tc.wantErr) || fake.reads != tc.wantCalls {
				t.Fatalf("preparation error = %v, SQL calls = %d, want %v and %d", err, fake.reads, tc.wantErr, tc.wantCalls)
			}
			if err == nil && (gotR != r || gotP != p) {
				t.Fatal("successful preparation did not return the saved request and proof")
			}
		})
	}
}

type preparationCall struct {
	name          string
	args, columns []any
	err           error
}

type preparationTx struct {
	pgx.Tx
	t     *testing.T
	calls []preparationCall
	reads int
}

func (tx *preparationTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	tx.t.Helper()
	if tx.reads >= len(tx.calls) {
		tx.t.Fatal("unexpected extra SQL statement")
	}
	call := tx.calls[tx.reads]
	tx.reads++
	if !strings.HasPrefix(sql, "-- name: "+call.name+" :one\n") || !reflect.DeepEqual(args, call.args) {
		tx.t.Fatalf("unexpected SQL statement or arguments at %s", call.name)
	}
	return preparationRow(call)
}

type preparationRow preparationCall

func (r preparationRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.columns) {
		return errors.New("unexpected scan shape")
	}
	for i, ptr := range dest {
		reflect.ValueOf(ptr).Elem().Set(reflect.ValueOf(r.columns[i]))
	}
	return nil
}
